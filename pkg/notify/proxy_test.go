package notify

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestTargetsSendThroughTheClientGiven(t *testing.T) {
	t.Parallel()
	var asked string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Host
		http.Error(w, "no tunnel", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
	read := func(purpose string) (map[string][]byte, bool, error) {
		if purpose != PurposeWebhook {
			return nil, false, nil
		}
		return map[string][]byte{"url": []byte("https://hook.example.test/s3cret")}, true, nil
	}
	targets, errs := Targets(read, client)
	if len(errs) != 0 || len(targets) != 1 {
		t.Fatalf("Targets gave %d targets and %v", len(targets), errs)
	}
	n := notice
	// The proxy refuses the tunnel, which is enough to show where the request went.
	_ = targets[0].Send(t.Context(), &n)
	if asked != "hook.example.test:443" {
		t.Errorf("the proxy was asked for %q, want hook.example.test:443", asked)
	}
}
