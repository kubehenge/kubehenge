package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	locationPrefix  = "/location/"
	defaultLocation = "local"
	urlKey          = "url"
	relayReadBound  = 10 * time.Second
	relayWriteBound = 30 * time.Second
	relayProbeEvery = 5 * time.Second
)

var locationID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

type locationRelay struct {
	startWatch  func(id string, loc *location)
	dir         string
	log         *slog.Logger
	read, write time.Duration
	probeEvery  time.Duration

	mu        sync.Mutex
	locations map[string]*location
}

type location struct {
	digest [sha256.Size]byte
	proxy  http.Handler
	probe  string
	base   http.RoundTripper
	auth   string

	mu       sync.Mutex
	down     bool
	failures int
}

func newLocationRelay(ctx context.Context, dir string, log *slog.Logger) *locationRelay {
	l := &locationRelay{
		dir: dir, log: log, read: relayReadBound, write: relayWriteBound, probeEvery: relayProbeEvery,
		locations: map[string]*location{},
	}
	l.startWatch = func(id string, loc *location) { go l.watch(ctx, id, loc) }
	return l
}

// A path outside /location/ is the default location's with the caller's own sign-in, which capmox uses until it has none.
func (l *locationRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	refuse := func(text string) { http.Error(w, text, http.StatusInternalServerError) }
	id, signed := defaultLocation, false
	if rest, ok := strings.CutPrefix(r.URL.Path, locationPrefix); ok {
		id, _, _ = strings.Cut(rest, "/")
		signed = true
	}
	loc, err := l.location(id)
	if err != nil {
		l.log.Warn("reading a location", "location", id, "error", err.Error())
		refuse("the relay does not know this location")
		return
	}
	if loc.isDown() {
		refuse("Proxmox VE is not reachable from the relay")
		return
	}
	r = r.Clone(r.Context())
	if signed {
		prefix := locationPrefix + id
		r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		r.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, prefix)
		r.Header.Del("Cookie")
		r.Header.Set("Authorization", loc.auth)
	}
	loc.proxy.ServeHTTP(w, r)
}

func (l *locationRelay) location(id string) (*location, error) {
	if !locationID.MatchString(id) {
		return nil, errors.New("not a location's name")
	}
	// Kubelet swaps a mounted Secret's ..data link as one, so one folder behind it holds one set.
	dir, err := filepath.EvalSymlinks(filepath.Join(l.dir, "..data"))
	if err != nil {
		dir = l.dir
	}
	values := map[string]string{}
	var all strings.Builder
	for _, key := range []string{urlKey, "fallbacks", "ca", "insecure", "token", "secret"} {
		raw, failed := os.ReadFile(filepath.Join(dir, id+"."+key)) //nolint:gosec // G304: the name is checked above
		if failed != nil && !errors.Is(failed, fs.ErrNotExist) {
			return nil, fmt.Errorf("reading %s.%s: %w", id, key, failed)
		}
		values[key] = strings.TrimSpace(string(raw))
		all.WriteString(strconv.Quote(values[key]))
	}
	digest := sha256.Sum256([]byte(all.String()))
	l.mu.Lock()
	defer l.mu.Unlock()
	if have := l.locations[id]; have != nil && have.digest == digest {
		return have, nil
	}
	loc, err := l.open(id, dir, values)
	if err != nil {
		return nil, err
	}
	loc.digest = digest
	l.locations[id] = loc
	return loc, nil
}

func (l *locationRelay) open(id, dir string, values map[string]string) (*location, error) {
	if values[urlKey] == "" || values["token"] == "" || values["secret"] == "" {
		return nil, errors.New("no address or token")
	}
	insecure, _ := strconv.ParseBool(values["insecure"])
	conn := pve.Config{URL: values[urlKey], Insecure: insecure}
	if values["ca"] != "" {
		conn.CAFile = filepath.Join(dir, id+".ca")
	}
	var fallbacks []string
	for f := range strings.SplitSeq(values["fallbacks"], ",") {
		if f = strings.TrimSpace(f); f != "" {
			fallbacks = append(fallbacks, f)
		}
	}
	if err := pve.SetFallbacks(conn.URL, fallbacks); err != nil {
		return nil, fmt.Errorf("the fallback addresses: %w", err)
	}
	upstream, transport, err := conn.Upstream()
	if err != nil {
		return nil, fmt.Errorf("reaching Proxmox VE: %w", err)
	}
	loc := &location{base: transport, auth: "PVEAPIToken=" + values["token"] + "=" + values["secret"]}
	loc.probe = upstream.JoinPath("/api2/json/version").String()
	proxy := relayProxy(upstream, transport, l.log)
	answerErrorsAs500(proxy, l.log)
	answered, failed := proxy.ModifyResponse, proxy.ErrorHandler
	proxy.ModifyResponse = func(resp *http.Response) error {
		loc.answered()
		return answered(resp)
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if loc.failed(r.Context().Err(), err) {
			l.log.Warn("Proxmox VE is not reachable, refusing calls until it answers", "location", id)
			l.startWatch(id, loc)
		}
		failed(w, r, err)
	}
	// The bound starts once the request's body is held, so a slow caller does not count against Proxmox VE.
	bounded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := l.write
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			bound = l.read
		}
		ctx, cancel := context.WithTimeout(r.Context(), bound)
		defer cancel()
		proxy.ServeHTTP(w, r.WithContext(ctx))
	})
	loc.proxy = relayHandler(bounded, func(w http.ResponseWriter, text string, _ int) {
		http.Error(w, text, http.StatusInternalServerError)
	})
	return loc, nil
}

func (l *locationRelay) watch(ctx context.Context, id string, loc *location) {
	tick := time.NewTicker(l.probeEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		l.mu.Lock()
		replaced := l.locations[id] != loc
		l.mu.Unlock()
		if replaced {
			return
		}
		if err := l.probe(ctx, loc); err == nil {
			loc.answered()
			l.log.Info("Proxmox VE answers again", "location", id)
			return
		}
	}
}

func (l *locationRelay) probe(ctx context.Context, loc *location) error {
	ctx, cancel := context.WithTimeout(ctx, l.read)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc.probe, http.NoBody)
	if err != nil {
		return fmt.Errorf("the probe: %w", err)
	}
	req.Header.Set("Authorization", loc.auth)
	resp, err := loc.base.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("the probe: %w", err)
	}
	_ = resp.Body.Close()
	return nil
}

func (loc *location) isDown() bool {
	loc.mu.Lock()
	defer loc.mu.Unlock()
	return loc.down
}

func (loc *location) answered() {
	loc.mu.Lock()
	defer loc.mu.Unlock()
	loc.down, loc.failures = false, 0
}

// It reports whether this failure is the one that takes the location down.
func (loc *location) failed(ended, err error) bool {
	if errors.Is(ended, context.Canceled) {
		return false
	}
	// A connection that was never made counts at once. A deadline, or a kept connection that broke,
	// as a restart of Proxmox VE's proxy does, counts twice in a row.
	dial := (*net.OpError)(nil)
	unmade := ended == nil && errors.As(err, &dial) && dial.Op == "dial"
	loc.mu.Lock()
	defer loc.mu.Unlock()
	loc.failures++
	if loc.failures < 2 && !unmade {
		return false
	}
	was := loc.down
	loc.down = true
	return !was
}
