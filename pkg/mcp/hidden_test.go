package mcp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

// The command is put together so that no scanner takes a test value for a real one.
const hiddenCluster = `{"variables":{
	"monitoring":{"enabled":true,"remoteWrite":{"url":"https://m.example/w?token=planted1"},
		"externalAlertmanagers":{"urls":["https://am.example/?api_key=planted2","https://b.example"]}},
	"nodeCustomisation":{"commands":["curl -u ` + `admin:planted3 https://x","echo ok"],
		"files":[{"path":"/etc/netrc","content":"machine m login u password planted4"}],
		"apiServerArgs":[{"name":"oidc-client-secret","value":"planted5"},
			{"name":"service-account-max-token-expiration","value":"24h"}]},
	"namespaceLabels":{"secret-sync":"enabled"}},
	"workerPools":[]}`

func shownVariables(t *testing.T, f *fake) map[string]any {
	t.Helper()
	res := callTool(t, f, "get_cluster", map[string]any{"namespace": "a", "cluster": "demo", "view": "cluster"})
	var out struct {
		Cluster struct {
			Variables map[string]any `json:"variables"`
		} `json:"cluster"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal([]byte(res.text), &out); err != nil || res.IsError {
		t.Fatal(err, res.text)
	}
	if strings.Contains(res.text, "planted") {
		t.Errorf("a secret is shown: %s", res.text)
	}
	for _, want := range []string{"24h", `"secret-sync":"enabled"`} {
		if !strings.Contains(res.text, want) {
			t.Errorf("lacks %s: %s", want, res.text)
		}
	}
	if out.Variables != nil {
		return out.Variables
	}
	return out.Cluster.Variables
}

func TestASettingSentBackAsShownKeepsItsValue(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"GET /api/clusters/a/demo": hiddenCluster}
	variables := shownVariables(t, f)
	custom := asType[map[string]any](variables["nodeCustomisation"])
	custom["commands"] = append([]any{"echo new"}, asType[[]any](custom["commands"])...)
	callTool(t, f, "change_trusted_settings", map[string]any{"namespace": "a", "cluster": "demo", "variables": variables})
	if len(f.asked) != 1 {
		t.Fatalf("asked %d times", len(f.asked))
	}
	body := string(f.asked[0].args.Body)
	for _, want := range []string{"planted1", "planted2", "planted3", "planted4", "planted5", "echo new"} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks %s: %s", want, body)
		}
	}
	if strings.Contains(body, "not shown") || strings.Contains(body, "REDACTED") {
		t.Errorf("a marker is stored: %s", body)
	}
}

func TestAHiddenValueThatCannotBeFoundIsRefused(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"GET /api/clusters/a/demo": hiddenCluster}
	edited := map[string]any{"nodeCustomisation": map[string]any{"commands": []any{"curl -u admin:[REDACTED] https://other"}}}
	for tool, args := range map[string]map[string]any{
		"change_trusted_settings": {"namespace": "a", "cluster": "demo", "variables": edited},
		"create_cluster":          {"namespace": "a", "name": "new", "class": "kubehenge-talos", "version": "v1.34.0", "variables": edited},
	} {
		res := callTool(t, f, tool, args)
		if !res.IsError || !strings.Contains(res.text, "variables.nodeCustomisation.commands[0]") ||
			!strings.Contains(res.text, "enter it in Kubehenge") {
			t.Errorf("%s: %s", tool, res.text)
		}
	}
	if len(f.asked) != 0 {
		t.Errorf("asked %d times", len(f.asked))
	}
}

func TestCertificatesAndLongTextFitAnAnswer(t *testing.T) {
	t.Parallel()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "corp"}, NotAfter: time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	raw, err := json.Marshal(map[string]any{"variables": map[string]any{
		"trustedCAs": certificate + certificate, "cni": strings.Repeat("A", 40000),
	}})
	if err != nil {
		t.Fatal(err)
	}
	f := newFake()
	f.answers = map[string]string{"GET /api/clusters/a/demo": string(raw)}
	res := callTool(t, f, "get_cluster", map[string]any{"namespace": "a", "cluster": "demo", "view": "cluster"})
	for _, want := range []string{"[2 certificates, not shown: CN=corp, ends 2030-01-02; CN=corp, ends 2030-01-02]"} {
		if res.IsError || !strings.Contains(res.text, want) {
			t.Errorf("lacks %s: %s", want, res.text)
		}
	}
}
