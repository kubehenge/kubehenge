package provisioner

import (
	"slices"
	"testing"
)

func envNames(t *testing.T, values map[string]any) []string {
	t.Helper()
	envs, ok := values["extraEnvs"].([]any)
	if !ok {
		return nil
	}
	var names []string
	for _, e := range envs {
		if m, ok := e.(map[string]any); ok {
			name, isString := m["name"].(string)
			if !isString {
				t.Fatal("an env has no name")
			}
			names = append(names, name)
		}
	}
	return names
}

// Flux's web sign-in calls an external issuer from the operator, which goes through the proxy.
func TestFluxWebSignInGoesThroughTheProxy(t *testing.T) {
	t.Parallel()
	g := &GitOps{Enabled: true, Engine: flux, UI: true, Hostname: "flux.example.org"}
	state := &gitOpsState{
		provider: &oidcProvider{IssuerURL: "https://id.example.org", CertificateAuthority: "pem"}, clientSecret: true,
		egress: egressEnv{url: "http://proxy.example:3128", noProxy: []string{".svc"}},
	}
	names := envNames(t, fluxOperatorValues(&Certificates{}, g, state))
	for _, want := range []string{"HTTPS_PROXY", "https_proxy", "NO_PROXY", "SSL_CERT_DIR"} {
		if !slices.Contains(names, want) {
			t.Errorf("the operator's environment %v lacks %s", names, want)
		}
	}
	state.egress = egressEnv{}
	if names = envNames(t, fluxOperatorValues(&Certificates{}, g, state)); slices.Contains(names, "HTTPS_PROXY") {
		t.Errorf("without a proxy the operator gets %v", names)
	}
	g.UI = false
	state.egress = egressEnv{url: "http://proxy.example:3128"}
	if names = envNames(t, fluxOperatorValues(&Certificates{}, g, state)); names != nil {
		t.Errorf("without the web interface the operator gets %v", names)
	}
}

// A repository over SSH does not go through an HTTP proxy, which the cluster check says.
func TestSSHRepositoryBehindAProxyWarns(t *testing.T) {
	t.Parallel()
	const ssh = `{"enabled":true,"auth":"deployKey","repository":{"url":"ssh://git@git.example.org/a/b.git"}}`
	const https = `{"enabled":true,"auth":"none","repository":{"url":"https://git.example.org/a/b.git"}}`
	proxied := &Hooks{Egress: Egress{URL: "http://proxy.example:3128"}}
	for name, tc := range map[string]struct {
		hooks *Hooks
		vars  map[string]string
		warns bool
	}{
		"ssh behind the management proxy": {proxied, map[string]string{gitopsVariable: ssh}, true},
		"ssh behind the cluster's proxy":  {&Hooks{}, map[string]string{gitopsVariable: ssh, egressVariable: `{"url":"http://own.example:3128"}`}, true},
		"ssh with the proxy off":          {proxied, map[string]string{gitopsVariable: ssh, egressVariable: `{"disabled":true}`}, false},
		"ssh without a proxy":             {&Hooks{}, map[string]string{gitopsVariable: ssh}, false},
		"https behind a proxy":            {proxied, map[string]string{gitopsVariable: https}, false},
	} {
		got := tc.hooks.sshSkipsProxy(withAddons(cluster(), tc.vars))
		if (len(got) == 1 && got[0] == SSHSkipsProxy) != tc.warns || len(got) > 1 {
			t.Errorf("%s: warnings %v, want one: %v", name, got, tc.warns)
		}
	}
}
