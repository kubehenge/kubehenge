package appliance

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyGivesHeadlampTheSavedProxy(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	ready := func(context.Context, []byte) error { return nil }
	s := settings("pve1")
	s.Proxy = &Proxy{URL: "http://proxy.example:3128"}
	if err := a.Apply(s, nil, "correct horse battery staple", ticket(), ready); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	raw, err := os.ReadFile(filepath.Join(a.Dir, HeadlampProxyEnvFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"HTTPS_PROXY=http://proxy.example:3128\n", "HTTP_PROXY=http://proxy.example:3128\n", "NO_PROXY="} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("headlamp's proxy file lacks %q: %s", want, raw)
		}
	}
}

func TestHeadlampReachesClustersDirectlyAndTrustsTheProxyCA(t *testing.T) {
	t.Parallel()
	a := &Appliance{Dir: t.TempDir(), HeadlampDir: t.TempDir(), ProxmoxURL: "https://pve.example:8006"}
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		t.Fatal(err)
	}
	s := settings("pve1")
	s.Proxy = &Proxy{URL: "http://proxy.example:3128", CABundle: certificatePEM(t)}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(a.workdir(), "settings.json"), raw, privateFile); err != nil {
		t.Fatal(err)
	}
	if err = a.HeadlampDirect([]string{"10.1.0.5", "api.cluster.example"}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(a.Dir, HeadlampProxyEnvFile)
	env, err := os.ReadFile(filepath.Join(a.Dir, HeadlampProxyEnvFile))
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(a.HeadlampDir, "outbound-ca.pem")
	for _, want := range []string{",10.1.0.5,api.cluster.example\n", "SSL_CERT_FILE=" + ca + "\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("headlamp's proxy file lacks %q: %s", want, env)
		}
	}
	if got, readErr := os.ReadFile(filepath.Join(a.HeadlampDir, "outbound-ca.pem")); readErr != nil || string(got) != s.OutboundCA() {
		t.Errorf("CA file = %q, %v", got, readErr)
	}
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.HeadlampDirect([]string{"10.1.0.5", "api.cluster.example"}); err != nil {
		t.Fatal(err)
	}
	if after, statErr := os.Stat(file); statErr != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("an unchanged list rewrote the file: %v", statErr)
	}
}
