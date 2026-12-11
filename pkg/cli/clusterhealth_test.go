package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func healthServer(t *testing.T, health, runs string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/clusters":
			_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
		case "GET /api/clusters/clusters/web/health":
			_, _ = io.WriteString(w, health)
		case "GET /api/runs":
			_, _ = io.WriteString(w, runs)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestClusterHealthSaysWhyAClusterIsUnwell(t *testing.T) {
	t.Parallel()
	url := healthServer(t,
		`{"verdict":"degraded","workload":"Its API does not answer.","attention":[{"severity":"error","what":"Add-on ingress failed","message":"timed out waiting for the condition","command":"kubehenge cluster addon apply web"}],
		"events":{"items":[{"type":"Warning","reason":"MachinesStalled","object":"Machine/web-cp-0","message":"no address","last":"2026-12-11T10:00:00Z"},{"type":"Normal","reason":"Scaled","object":"x","message":"fine","last":"2026-12-11T10:01:00Z"}]}}`,
		`[{"namespace":"clusters","cluster":"web","what":"Upgrade to v1.37.2","state":"failed","error":"control plane did not roll"},
		{"namespace":"clusters","cluster":"other","what":"Scale","state":"failed","error":"another cluster's"},
		{"namespace":"clusters","cluster":"web","what":"Backup","state":"succeeded"}]`)
	out, err := runCluster(t, url, parityToken, "health", "web")
	if err != nil {
		t.Fatal(err)
	}
	wants := []string{
		"Health of web: degraded", "Its API does not answer.", "error  Add-on ingress failed", "timed out waiting",
		"run: kubehenge cluster addon apply web", "Upgrade to v1.37.2 (failed)", "control plane did not roll",
		"MachinesStalled Machine/web-cp-0: no address",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"another cluster's", "Scaled", "Backup"} {
		if strings.Contains(out, not) {
			t.Errorf("output holds %q:\n%s", not, out)
		}
	}
}

func TestClusterHealthOfAHealthyClusterIsShort(t *testing.T) {
	t.Parallel()
	url := healthServer(t, `{"verdict":"healthy","attention":[],"events":{"items":[]}}`, "[]")
	out, err := runCluster(t, url, parityToken, "health", "web")
	if err != nil || strings.TrimSpace(out) != "Health of web: healthy" {
		t.Errorf("output %q, %v", out, err)
	}
	if _, err = runCluster(t, url, parityToken, "health", "nope"); err == nil {
		t.Error("an unknown cluster was accepted")
	}
	out, err = runCluster(t, url, parityToken, "health", "web", "-o", "json")
	if err != nil || !strings.Contains(out, "\"verdict\": \"healthy\"") {
		t.Errorf("json output %q, %v", out, err)
	}
}
