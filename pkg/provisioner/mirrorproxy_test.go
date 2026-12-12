package provisioner

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestMirrorsViaProxyNamesInternalHostsTheListMisses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		addresses, noProxy, want []string
	}{
		"a private address":   {[]string{"https://10.0.0.5:5000"}, nil, []string{"10.0.0.5"}},
		"covered by a range":  {[]string{"https://10.0.0.5:5000"}, []string{"10.0.0.0/24"}, nil},
		"an internal name":    {[]string{"https://mirror.corp"}, nil, []string{"mirror.corp"}},
		"covered by a suffix": {[]string{"https://mirror.corp"}, []string{".corp"}, nil},
		"a public host":       {[]string{"https://registry.example.org"}, nil, nil},
		"a short name":        {[]string{"http://mirror:5000"}, nil, []string{"mirror"}},
		"listed once":         {[]string{"https://10.0.0.5/a", "https://10.0.0.5/b"}, nil, []string{"10.0.0.5"}},
		"a bad address":       {[]string{"://"}, nil, nil},
	} {
		if got := MirrorsViaProxy(tc.addresses, tc.noProxy); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestValidatorWarnsOfMirrorsTheProxyIsAsked(t *testing.T) {
	t.Parallel()
	h, _ := hooksFor(t)
	h.Egress = Egress{URL: "http://proxy.example.org:3128"}
	c := withAddons(networkCluster("192.168.1.1", 24), map[string]string{registryMirrorsVariable: `[{"registry":"docker.io","endpoints":["https://10.9.9.9:5000"]}]`})
	warnings, err := (&ClusterValidator{Hooks: h}).ValidateCreate(context.Background(), c)
	if err != nil || !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "10.9.9.9") }) {
		t.Errorf("warnings = %v, error = %v", warnings, err)
	}
}

func TestClusterWarnsOfMirrorsTheProxyIsAsked(t *testing.T) {
	t.Parallel()
	mirror := map[string]string{registryMirrorsVariable: `[{"registry":"docker.io","endpoints":["https://10.9.9.9:5000"]}]`}
	h, _ := hooksFor(t)
	h.Egress = Egress{URL: "http://proxy.example.org:3128"}
	warnings := h.mirrorProxyWarnings(nil, withAddons(networkCluster("192.168.1.1", 24), mirror))
	if len(warnings) != 1 || !strings.Contains(warnings[0], "10.9.9.9") {
		t.Errorf("a mirror the management proxy would be asked: %v", warnings)
	}
	h.Egress.NoProxy = []string{"10.9.9.0/24"}
	if warnings = h.mirrorProxyWarnings(nil, withAddons(networkCluster("192.168.1.1", 24), mirror)); len(warnings) != 0 {
		t.Errorf("a mirror the exceptions cover: %v", warnings)
	}
	h.Egress = Egress{}
	if warnings = h.mirrorProxyWarnings(nil, withAddons(networkCluster("192.168.1.1", 24), mirror)); len(warnings) != 0 {
		t.Errorf("no proxy at all: %v", warnings)
	}
	own := map[string]string{registryMirrorsVariable: mirror[registryMirrorsVariable], egressVariable: `{"url":"http://own.example.org:3128"}`}
	if warnings = h.mirrorProxyWarnings(nil, withAddons(networkCluster("192.168.1.1", 24), own)); len(warnings) != 1 {
		t.Errorf("the cluster's own proxy: %v", warnings)
	}
}
