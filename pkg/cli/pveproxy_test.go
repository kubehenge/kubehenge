package cli

import (
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestPVERelayPassesACallOnUnchanged(t *testing.T) {
	t.Parallel()
	var method, path, query, auth, body string
	pveServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		method, path, query, auth, body = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), string(raw)
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("answer"))
	}))
	t.Cleanup(pveServer.Close)
	upstream, err := url.Parse(pveServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(pveRelay(upstream, http.DefaultTransport, slog.New(slog.DiscardHandler)))
	t.Cleanup(relay.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, relay.URL+"/api2/json/nodes/a/qemu?x=1", strings.NewReader("vmid=100"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "PVEAPIToken=u@pve!t=s3cret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTeapot || string(got) != "answer" {
		t.Errorf("answer = %d %q", resp.StatusCode, got)
	}
	if method != http.MethodPost || path != "/api2/json/nodes/a/qemu" || query != "x=1" || auth != "PVEAPIToken=u@pve!t=s3cret" || body != "vmid=100" {
		t.Errorf("Proxmox VE received %s %s?%s %q %q", method, path, query, auth, body)
	}
}

func TestPVERelayFailsOverBetweenAddresses(t *testing.T) {
	t.Parallel()
	live := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte(r.Method + " " + string(raw))) //nolint:gosec // G705: a test server echoing the request as plain text
	}))
	t.Cleanup(live.Close)
	closed := func() string {
		s := httptest.NewTLSServer(http.NotFoundHandler())
		s.Close()
		return s.URL
	}
	for name, c := range map[string]struct {
		live         bool
		method, body string
		wantStatus   int
		wantBody     string
	}{
		"a read":                    {true, http.MethodGet, "", http.StatusOK, "GET "},
		"a write with a body":       {true, http.MethodPost, "vmid=100", http.StatusOK, "POST vmid=100"},
		"every address down, read":  {false, http.MethodGet, "", http.StatusBadGateway, ""},
		"every address down, write": {false, http.MethodPost, "vmid=100", http.StatusBadGateway, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			primary, fallback := closed(), closed()
			if c.live {
				fallback = live.URL
			}
			if err := pve.SetFallbacks(primary, []string{fallback}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pve.SetFallbacks(primary, nil) })
			upstream, transport, err := pve.Config{URL: primary, Insecure: true}.Upstream()
			if err != nil {
				t.Fatal(err)
			}
			relay := httptest.NewServer(pveRelay(upstream, transport, slog.New(slog.DiscardHandler)))
			t.Cleanup(relay.Close)
			req, err := http.NewRequestWithContext(t.Context(), c.method, relay.URL+"/api2/json/version", strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			got, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != c.wantStatus || (c.wantBody != "" && string(got) != c.wantBody) {
				t.Errorf("answer = %d %q, want %d %q", resp.StatusCode, got, c.wantStatus, c.wantBody)
			}
		})
	}
}

func TestPVERelayAnswersAFailureAsAnInternalErrorOnlyForClusterAPI(t *testing.T) {
	t.Parallel()
	const gone = `{"data":null,"message":"Configuration file does not exist"}`
	pveServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, err := strconv.Atoi(r.URL.Query().Get("status"))
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		packed := gzip.NewWriter(w)
		_, _ = packed.Write([]byte(gone))
		_ = packed.Close()
	}))
	t.Cleanup(pveServer.Close)
	upstream, err := url.Parse(pveServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	down, err := url.Parse("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	relay := func(to *url.URL, handler func(*url.URL, http.RoundTripper, *slog.Logger) http.Handler) string {
		s := httptest.NewServer(handler(to, http.DefaultTransport, slog.New(slog.DiscardHandler)))
		t.Cleanup(s.Close)
		return s.URL
	}
	capi, other, unreached := relay(upstream, clusterAPIRelay), relay(upstream, pveRelay), relay(down, clusterAPIRelay)
	call := func(base string, status int, body string) (int, string, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api2/json/nodes/a/qemu?status="+strconv.Itoa(status), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(got)
	}
	const plain = "text/plain; charset=utf-8"
	for status, failed := range map[int]bool{
		400: false, 401: false, 403: false, 500: false, 501: false,
		404: true, 429: true, 502: true, 503: true, 504: true, 595: true, 596: true, 599: true,
	} {
		code, kind, got := call(capi, status, "")
		wantStatus, wantType, want := status, "application/json", gone
		if failed {
			wantStatus, wantType = http.StatusInternalServerError, plain
			want = "Proxmox VE answered " + strconv.Itoa(status) + " "
		}
		if code != wantStatus || kind != wantType || !strings.HasPrefix(got, want) ||
			failed && (!strings.Contains(got, "Configuration file is missing") || strings.Contains(got, "does not exist")) {
			t.Errorf("%d: answered %d %q %q", status, code, kind, got)
		}
	}
	for _, status := range []int{404, 596} {
		if code, kind, got := call(other, status, ""); code != status || kind != "application/json" || got != gone {
			t.Errorf("without the flag, %d: answered %d %q %q", status, code, kind, got)
		}
	}
	for name, c := range map[string]struct{ base, body string }{
		"no connection": {unreached, ""},
		"a large body":  {capi, strings.Repeat("a", maxRelayBody+1)},
	} {
		if code, kind, got := call(c.base, 200, c.body); code != http.StatusInternalServerError || kind != plain {
			t.Errorf("%s: answered %d %q %q", name, code, kind, got)
		}
	}
}

func TestPVERelayRefusesALargeBody(t *testing.T) {
	t.Parallel()
	upstream, err := url.Parse("https://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(pveRelay(upstream, http.DefaultTransport, slog.New(slog.DiscardHandler)))
	t.Cleanup(relay.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, relay.URL, strings.NewReader(strings.Repeat("x", maxRelayBody+1)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", resp.StatusCode)
	}
}

func TestPVEProxyRefusesAListenAddressThatIsNotLoopback(t *testing.T) {
	t.Parallel()
	for listen, ok := range map[string]bool{"127.0.0.1:8006": true, "[::1]:8006": true, "0.0.0.0:8006": false, ":8006": false, "10.0.0.5:8006": false, "localhost": false} {
		if got := loopbackAddress(listen); got != ok {
			t.Errorf("%s: loopbackAddress = %v, want %v", listen, got, ok)
		}
	}
	if err := runPVEProxy(t.Context(), nil, "0.0.0.0:8006", pveRelay); err == nil {
		t.Error("a listen address on every interface was accepted")
	}
}
