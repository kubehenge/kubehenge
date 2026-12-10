package appliance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSavedTransportCloneGoesThroughTheSavedProxy(t *testing.T) {
	t.Parallel()
	var asked string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Host
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(proxy.Close)
	dir := t.TempDir()
	a := &Appliance{Dir: dir}
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		t.Fatal(err)
	}
	s := settings("pve1")
	s.Proxy = &Proxy{URL: proxy.URL}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(a.workdir(), "settings.json"), raw, privateFile); err != nil {
		t.Fatal(err)
	}
	transport, err := (&SavedTransport{Dir: dir}).Clone()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Get("http://public.example.test/directory") //nolint:noctx // a test server
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if asked != "public.example.test" {
		t.Errorf("the proxy was asked for %q, want public.example.test", asked)
	}
}
