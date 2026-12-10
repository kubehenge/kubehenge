package cli

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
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

func TestPVEProxyRefusesAListenAddressThatIsNotLoopback(t *testing.T) {
	t.Parallel()
	for listen, ok := range map[string]bool{"127.0.0.1:8006": true, "[::1]:8006": true, "0.0.0.0:8006": false, ":8006": false, "10.0.0.5:8006": false, "localhost": false} {
		if got := loopbackAddress(listen); got != ok {
			t.Errorf("%s: loopbackAddress = %v, want %v", listen, got, ok)
		}
	}
	if err := runPVEProxy(t.Context(), nil, "0.0.0.0:8006"); err == nil {
		t.Error("a listen address on every interface was accepted")
	}
}
