package appliance

import (
	"context"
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
	if err := a.Apply(s, "correct horse battery staple", ticket(), ready); err != nil {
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
