package appliance

import (
	"context"
	"crypto/x509"
	"errors"
	"slices"
	"strings"
	"testing"
)

func answering(hosts ...string) SiteChains {
	chain := []*x509.Certificate{{}}
	return func(_ context.Context, _ *Settings, host string) ([]*x509.Certificate, error) {
		if slices.Contains(hosts, host) {
			return chain, nil
		}
		return nil, context.DeadlineExceeded
	}
}

func TestCheckSiteWarnsOfAHostThatDoesNotAnswerWithoutASiteCA(t *testing.T) {
	t.Parallel()
	a := &Appliance{SiteChains: answering("factory.talos.dev", "ghcr.io", "registry.k8s.io", "registry-1.docker.io", "tuf-repo-cdn.sigstore.dev")}
	got := a.CheckSite(t.Context(), &Settings{})
	if len(got.Errors) != 0 || len(got.Warnings) != 2 {
		t.Fatalf("errors %q, warnings %q", got.Errors, got.Warnings)
	}
	if !strings.HasPrefix(got.Warnings[0], "github.com did not answer") || strings.Contains(got.Warnings[0], "mirror") ||
		!strings.HasPrefix(got.Warnings[1], "quay.io did not answer") || !strings.Contains(got.Warnings[1], "registry mirror") {
		t.Errorf("warnings %q", got.Warnings)
	}
}

func TestCheckSiteNamesAProxyThatAsksForALogin(t *testing.T) {
	t.Parallel()
	a := &Appliance{SiteChains: func(context.Context, *Settings, string) ([]*x509.Certificate, error) {
		return nil, errors.New("github.com: Proxy Authentication Required")
	}}
	got := a.CheckSite(t.Context(), &Settings{})
	if len(got.Warnings) != 1 || !strings.HasPrefix(got.Warnings[0], "The proxy asks for credentials.") {
		t.Errorf("warnings %q", got.Warnings)
	}
}

func TestCheckSiteSkipsHostsAMirrorCovers(t *testing.T) {
	t.Parallel()
	a := &Appliance{SiteChains: answering("factory.talos.dev", "github.com", "ghcr.io", "registry.k8s.io", "registry-1.docker.io", "tuf-repo-cdn.sigstore.dev")}
	got := a.CheckSite(t.Context(), &Settings{
		RegistryMirrors: map[string][]string{"quay.io": {"https://mirror.example"}},
	})
	if len(got.Warnings) != 1 || !strings.HasPrefix(got.Warnings[0], "mirror.example did not answer") {
		t.Errorf("warnings %q", got.Warnings)
	}
}

func TestCheckSiteWarnsOfAnUnreachedHostWithASiteCA(t *testing.T) {
	t.Parallel()
	c := newInspected(t)
	a := &Appliance{sitePublic: x509.NewCertPool(), SiteChains: fakeChains(map[string][]*x509.Certificate{"ghcr.io": certs(c.leaf, c.intermediate)})}
	got := a.CheckSite(t.Context(), &Settings{SiteCA: c.root.pem()})
	if !slices.ContainsFunc(got.Warnings, func(w string) bool { return strings.HasPrefix(w, "github.com did not answer") }) {
		t.Errorf("warnings %q", got.Warnings)
	}
}

func TestCheckSiteProbesDockerHubsPullHost(t *testing.T) {
	t.Parallel()
	a := &Appliance{SiteChains: answering("factory.talos.dev", "github.com", "ghcr.io", "registry.k8s.io", "quay.io", "docker.io", "tuf-repo-cdn.sigstore.dev")}
	got := a.CheckSite(t.Context(), &Settings{})
	if len(got.Warnings) != 1 || !strings.HasPrefix(got.Warnings[0], "registry-1.docker.io did not answer") || !strings.Contains(got.Warnings[0], "registry mirror") {
		t.Errorf("warnings %q", got.Warnings)
	}
}
