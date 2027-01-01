package cli

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type relayTimeouts struct {
	read, write, probe time.Duration
}

type locationRelay struct {
	dir      string
	timeouts relayTimeouts
	log      *slog.Logger

	mu    sync.Mutex
	known map[string]*location
}

type location struct {
	digest  [sha256.Size]byte
	name    string
	handler http.Handler
	probe   func(context.Context) error

	mu      sync.Mutex
	down    bool
	expired int
}

var locationName = regexp.MustCompile("^[a-z0-9][a-z0-9-]*$")

func (r *locationRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	rest, ok := strings.CutPrefix(req.URL.Path, "/location/")
	name, path, _ := strings.Cut(rest, "/")
	if !ok || !locationName.MatchString(name) {
		http.Error(w, "the relay serves /location/<name> only", http.StatusInternalServerError)
		return
	}
	l, err := r.location(name)
	if err != nil {
		r.log.Warn("reading a location", "location", name, "error", err.Error())
		http.Error(w, "the relay has no usable location "+name, http.StatusInternalServerError)
		return
	}
	if l.isDown() {
		http.Error(w, "Proxmox VE at location "+name+" is unreachable", http.StatusInternalServerError)
		return
	}
	limit := r.timeouts.write
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		limit = r.timeouts.read
	}
	ctx, cancel := context.WithTimeout(req.Context(), limit)
	defer cancel()
	out := req.Clone(ctx)
	out.URL.RawPath = strings.TrimPrefix(req.URL.RawPath, "/location/"+name)
	out.URL.Path = "/" + path
	l.handler.ServeHTTP(w, out)
}

func (r *locationRelay) location(name string) (*location, error) {
	values := map[string]string{}
	for _, key := range []string{"url", "ca", "token", "secret"} {
		// The name matched locationName, so it cannot leave the directory.
		data, err := os.ReadFile(filepath.Join(r.dir, name+"."+key)) //nolint:gosec
		if err != nil && (key != "ca" || !errors.Is(err, os.ErrNotExist)) {
			return nil, fmt.Errorf("reading its %s: %w", key, err)
		}
		values[key] = strings.TrimSpace(string(data))
	}
	digest := sha256.Sum256([]byte(values["url"] + "\x00" + values["ca"] + "\x00" + values["token"] + "\x00" + values["secret"]))
	r.mu.Lock()
	defer r.mu.Unlock()
	if l := r.known[name]; l != nil && l.digest == digest {
		return l, nil
	}
	l, err := r.newLocation(name, values)
	if err != nil {
		return nil, err
	}
	l.digest = digest
	r.known[name] = l
	return l, nil
}

func (r *locationRelay) newLocation(name string, values map[string]string) (*location, error) {
	upstream, err := url.Parse(strings.TrimSuffix(strings.TrimSuffix(values["url"], "/"), "/api2/json"))
	if err != nil || upstream.Scheme != "https" || upstream.Host == "" {
		return nil, fmt.Errorf("its url %q is not an HTTPS address", values["url"])
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if values["ca"] != "" {
		config.RootCAs = x509.NewCertPool()
		if !config.RootCAs.AppendCertsFromPEM([]byte(values["ca"])) {
			return nil, errors.New("its ca holds no certificate")
		}
	}
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSClientConfig:     config,
		TLSHandshakeTimeout: 5 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	}
	log := r.log.With("location", name)
	l := &location{name: name}
	proxy := relayProxy(upstream, transport, log)
	authorization := "PVEAPIToken=" + values["token"] + "=" + values["secret"]
	proxy.Rewrite = func(p *httputil.ProxyRequest) {
		p.SetURL(upstream)
		p.Out.Header.Set("Authorization", authorization)
	}
	answerErrorsAs500(proxy, log)
	asError := proxy.ErrorHandler
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		r.failed(l, err, log)
		asError(w, req, err)
	}
	answered := proxy.ModifyResponse
	proxy.ModifyResponse = func(resp *http.Response) error {
		l.answered()
		return answered(resp)
	}
	l.probe = func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, r.timeouts.read)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.JoinPath("/api2/json/version").String(), nil)
		if err != nil {
			return fmt.Errorf("building the probe: %w", err)
		}
		resp, err := transport.RoundTrip(req)
		if err != nil {
			return fmt.Errorf("probing: %w", err)
		}
		return resp.Body.Close()
	}
	l.handler = relayHandler(proxy, func(w http.ResponseWriter, text string, _ int) {
		http.Error(w, text, http.StatusInternalServerError)
	})
	return l, nil
}

func (r *locationRelay) failed(l *location, err error, log *slog.Logger) {
	if errors.Is(err, context.Canceled) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if errors.Is(err, context.DeadlineExceeded) {
		l.expired++
		if l.expired < 2 {
			return
		}
	}
	if l.down {
		return
	}
	l.down = true
	log.Warn("location is unreachable", "error", err.Error())
	// The probe outlives the request that failed.
	go r.await(l, log) //nolint:contextcheck,gosec
}

func (r *locationRelay) await(l *location, log *slog.Logger) {
	for {
		time.Sleep(r.timeouts.probe)
		if err := l.probe(context.Background()); err == nil {
			break
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down, l.expired = false, 0
	log.Info("location answers again")
}

func (l *location) isDown() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.down
}

func (l *location) answered() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expired = 0
}
