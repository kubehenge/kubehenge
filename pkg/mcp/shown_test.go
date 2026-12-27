package mcp

import (
	"strings"
	"testing"
)

func TestSettingsAreShownWithSecretsNamed(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{
		"GET /api/setup": `{"settings":{"proxy":{"url":"http://proxy:3128","user":"svc","passwordSet":true},
			"registryMirrors":{"docker.io":["https://mirror"]},"siteCA":"PEM"}}`,
		"GET /api/clusters/a/demo": `{"variables":{"egressProxy":{"url":"http://proxy:3128"},
			"nodeCustomisation":{"kubeletArgs":[{"name":"some-token","value":"planted1"}],
			"auditWebhook":{"secret":"audit-hook"}}},"workerPools":[{"name":"w","nodes":{"labels":{"zone":"b"}}}]}`,
	}
	setup := callTool(t, f, "get_appliance", map[string]any{"view": "setup"})
	for _, want := range []string{`"password":"set, not shown"`, `"docker.io":["https://mirror"]`, `"siteCA":"PEM"`} {
		if !strings.Contains(setup.text, want) {
			t.Errorf("setup lacks %s: %s", want, setup.text)
		}
	}
	cluster := callTool(t, f, "get_cluster", map[string]any{"namespace": "a", "cluster": "demo", "view": "cluster"})
	for _, want := range []string{`"egressProxy":{"url"`, `"value":"set, not shown"`, `"secret":"audit-hook"`, `"zone":"b"`} {
		if !strings.Contains(cluster.text, want) {
			t.Errorf("cluster lacks %s: %s", want, cluster.text)
		}
	}
	if strings.Contains(cluster.text, "planted1") {
		t.Errorf("a secret is shown: %s", cluster.text)
	}
}
