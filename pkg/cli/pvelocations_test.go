package cli

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeLocation struct {
	mu        sync.Mutex
	path      string
	auth      string
	status    int
	hang      bool
	abort     bool
	srv       *httptest.Server
	dir       string
	log       bytes.Buffer
	relay     *locationRelay
	frontDoor *httptest.Server
}

func newFakeLocation(t *testing.T) *fakeLocation {
	t.Helper()
	f := &fakeLocation{status: http.StatusOK, dir: t.TempDir()}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.path, f.auth = r.URL.EscapedPath(), r.Header.Get("Authorization")
		status, hang, abort := f.status, f.hang, f.abort
		f.mu.Unlock()
		if abort {
			panic(http.ErrAbortHandler)
		}
		if hang {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(f.srv.Close)
	for key, value := range map[string]string{"url": f.srv.URL, "insecure": "true", "token": "capi@pve!t", "secret": "first"} {
		f.put(t, key, value)
	}
	f.relay = newLocationRelay(t.Context(), f.dir, slog.New(slog.NewTextHandler(&lockedWriter{w: &f.log, mu: &f.mu}, nil)))
	f.relay.read, f.relay.write, f.relay.probeEvery = 200*time.Millisecond, 200*time.Millisecond, 20*time.Millisecond
	f.frontDoor = httptest.NewServer(f.relay)
	t.Cleanup(f.frontDoor.Close)
	return f
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p) //nolint:wrapcheck // a test writer
}

func (f *fakeLocation) put(t *testing.T, key, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "local."+key), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeLocation) set(status int, hang bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.hang = status, hang
}

func (f *fakeLocation) seen() (path, auth string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.path, f.auth
}

func (f *fakeLocation) call(t *testing.T, path string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.frontDoor.URL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "PVEAPIToken=own@pve!t=own")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestPVELocationSignsItsPathAndReadsARotatedToken(t *testing.T) {
	t.Parallel()
	f := newFakeLocation(t)
	for _, c := range []struct{ secret, path, wantPath, wantAuth string }{
		{"first", "/location/local/api2/json/access/users/a%40pve", "/api2/json/access/users/a%40pve", "PVEAPIToken=capi@pve!t=first"},
		{"second", "/location/local/api2/json/nodes", "/api2/json/nodes", "PVEAPIToken=capi@pve!t=second"},
		{"second", "/api2/json/nodes", "/api2/json/nodes", "PVEAPIToken=own@pve!t=own"},
	} {
		f.put(t, "secret", c.secret)
		if got := f.call(t, c.path); got != http.StatusOK {
			t.Fatalf("%s = %d", c.path, got)
		}
		if path, auth := f.seen(); path != c.wantPath || auth != c.wantAuth {
			t.Errorf("%s reached Proxmox VE as %s %q", c.path, path, auth)
		}
	}
	for _, path := range []string{"/location/other/api2/json/nodes", "/location/../api2/json/nodes", "/location/"} {
		if got := f.call(t, path); got != http.StatusInternalServerError {
			t.Errorf("%s = %d, want 500", path, got)
		}
	}
}

func TestPVELocationRefusesAtOnceUntilItsProbeAnswers(t *testing.T) {
	t.Parallel()
	const path = "/location/local/api2/json/nodes"
	f := newFakeLocation(t)
	f.set(http.StatusOK, true)
	for range 2 {
		if got := f.call(t, path); got != http.StatusInternalServerError {
			t.Fatalf("a call that times out = %d", got)
		}
	}
	loc, err := f.relay.location("local")
	if err != nil || !loc.isDown() {
		t.Fatalf("two timeouts in a row: down %v, %v", loc != nil && loc.isDown(), err)
	}
	f.set(http.StatusUnauthorized, false)
	for deadline := time.Now().Add(5 * time.Second); loc.isDown(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the probe did not bring the location back")
		}
	}
	f.set(http.StatusOK, false)
	if got := f.call(t, path); got != http.StatusOK {
		t.Errorf("after the probe answered = %d", got)
	}
	f.srv.Close()
	if got := f.call(t, path); got != http.StatusInternalServerError || !loc.isDown() {
		t.Errorf("a failed connection = %d, down %v", got, loc.isDown())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(f.log.String(), "first") {
		t.Errorf("the log holds the token: %s", f.log.String())
	}
}

type slowBody struct {
	wait time.Duration
	sent bool
}

func (s *slowBody) Read(p []byte) (int, error) {
	if s.sent {
		return 0, io.EOF
	}
	time.Sleep(s.wait)
	s.sent = true
	return copy(p, "a=b"), nil
}

func TestPVELocationCountsNeitherASlowCallerNorOneBrokenConnection(t *testing.T) {
	t.Parallel()
	const path = "/location/local/api2/json/nodes"
	f := newFakeLocation(t)
	post := func(body io.Reader) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, body)
		w := httptest.NewRecorder()
		f.relay.ServeHTTP(w, req)
		return w.Code
	}
	if got := post(&slowBody{wait: 2 * f.relay.write}); got != http.StatusOK {
		t.Fatalf("a slow caller = %d", got)
	}
	f.mu.Lock()
	f.abort = true
	f.mu.Unlock()
	loc, err := f.relay.location("local")
	if err != nil {
		t.Fatal(err)
	}
	for i, down := range []bool{false, true} {
		if got := post(strings.NewReader("a=b")); got != http.StatusInternalServerError || loc.isDown() != down {
			t.Fatalf("broken connection %d = %d, down %v", i+1, got, loc.isDown())
		}
	}
}
