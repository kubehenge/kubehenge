package provisioner

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The password p@ss:word, as the appliance writes it into the address.
const credentialedProxy = "http://user:p%40ss%3Aword@proxy.example.org:3128" //nolint:gosec // a fake address

func TestAddOnsTakeAProxyWithCredentialsFromASecret(t *testing.T) {
	t.Parallel()
	env := Egress{URL: credentialedProxy}.resolve(clusterWithRanges(), &EgressProxy{})
	values, err := json.Marshal(env.values())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(values), "word") || !strings.Contains(string(values), `"secretKeyRef":{"key":"HTTPS_PROXY","name":"`+env.auth.name+`"}`) {
		t.Errorf("add-on values: %s", values)
	}
	if got := withUserinfo(env.url, env.auth.userinfo); got != credentialedProxy {
		t.Errorf("the address in the Secret is %q", got)
	}
	moved := Egress{URL: strings.Replace(credentialedProxy, "proxy.example.org", "moved.example.org", 1)}.resolve(clusterWithRanges(), &EgressProxy{})
	if moved.auth.name == env.auth.name {
		t.Error("a new address keeps the Secret's name, so the add-ons keep the old one")
	}
}

func TestAProxyThatCannotBeReadStaysOutOfTheValues(t *testing.T) {
	t.Parallel()
	unreadable := strings.Replace(credentialedProxy, "%40", " %", 1)
	env := Egress{URL: unreadable}.resolve(clusterWithRanges(), &EgressProxy{})
	values, err := json.Marshal(env.values())
	if err != nil {
		t.Fatal(err)
	}
	if env.on() || strings.Contains(string(values), "word") {
		t.Errorf("add-on values: %s", values)
	}
}

func TestFluxGetsTheSecretWithoutItsWebInterface(t *testing.T) {
	t.Parallel()
	h := newGitOpsHarness(t, `{"enabled":true,"engine":"flux"}`)
	h.r.Egress = Egress{URL: credentialedProxy}
	h.run()
	name := h.r.Egress.resolve(h.c, &EgressProxy{}).auth.name
	err := h.workload.Create(t.Context(), &corev1.Secret{Namespace: fluxNamespace, Name: name})
	if !apierrors.IsAlreadyExists(err) {
		t.Errorf("flux-system had no Secret of the proxy: %v", err)
	}
}

func TestTheAPIServerTakesThePasswordOnlyForAnOutsideAddressThroughTheProxy(t *testing.T) {
	t.Parallel()
	const (
		kubeadm = `{"kind":"KubeadmControlPlaneTemplate","spec":{"template":{"spec":{"kubeadmConfigSpec":{"clusterConfiguration":{"apiServer":{"extraEnvs":[{"name":"HTTPS_PROXY","value":"http://proxy.example.org:3128"}]}}}}}}}`
		talos   = `{"kind":"TalosControlPlaneTemplate","spec":{"template":{"spec":{"controlPlaneConfig":{"controlplane":{"strategicPatches":["{\"kind\":\"KubeAPIServerConfig\",\"env\":{\"HTTPS_PROXY\":\"http://proxy.example.org:3128\"}}"]}}}}}}`
		issuer  = `[{"issuerURL":"https://sso.example.net","clientID":"kubernetes"}]`
		webhook = `{"auditWebhook":{"secret":"audit"}}`
	)
	for name, tc := range map[string]struct {
		variables map[string]string
		noProxy   []string
		want      bool
	}{
		"nothing outside":    {want: false},
		"an issuer":          {variables: map[string]string{"oidc": issuer}, want: true},
		"an excepted issuer": {variables: map[string]string{"oidc": issuer}, noProxy: []string{".example.net"}, want: false},
		"an audit webhook":   {variables: map[string]string{NodeCustomisationVariable: webhook}, want: true},
	} {
		c := withAddons(cluster(), tc.variables)
		h, kube := hooksFor(t, c, &corev1.Secret{Namespace: c.Namespace, Name: "audit", Data: map[string][]byte{
			"kubeconfig": []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: a\n  cluster:\n    server: https://audit.example.net\n"),
		}})
		h.Egress, h.Client = Egress{URL: credentialedProxy, NoProxy: tc.noProxy}, kube
		for _, object := range []string{kubeadm, talos} {
			ops, err := h.proxyCredentials(t.Context(), c, &runtimehooksv1.GeneratePatchesRequestItem{Object: runtime.RawExtension{Raw: []byte(object)}})
			if err != nil {
				t.Fatal(err)
			}
			out, err := json.Marshal(ops)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(out), "p%40ss"); got != tc.want {
				t.Errorf("%s: %s", name, out)
			}
		}
	}
}

func TestNodesTakeAProxyWithCredentials(t *testing.T) {
	t.Parallel()
	h, c := hooksFor(t, cluster())
	h.Egress, h.Client = Egress{URL: credentialedProxy}, c
	item := func(object string) *runtimehooksv1.GeneratePatchesRequestItem {
		return &runtimehooksv1.GeneratePatchesRequestItem{Object: runtime.RawExtension{Raw: []byte(object)}}
	}
	patched := func(object string) string {
		t.Helper()
		ops, err := h.proxyCredentials(t.Context(), cluster(), item(object))
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(ops)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	got := patched(`{"kind":"RKE2ConfigTemplate","spec":{"template":{"spec":{"files":[{"path":"/etc/kubehenge/node-site.sh","content":"cat <<'KUBEHENGE_PROXY'\nKUBEHENGE_PROXY\ncase\n"}]}}}}`)
	if !strings.Contains(got, `KUBEHENGE_PROXY\nsed -i `) || !strings.Contains(got, `/files/0/content`) {
		t.Errorf("the script takes no credentials: %s", got)
	}
	if strings.Contains(got, "word") || !strings.Contains(got, `"path":"/etc/kubehenge/proxy-auth"`) {
		t.Errorf("a node with a boot script: %s", got)
	}
	secrets := &corev1.SecretList{}
	if err := c.List(t.Context(), secrets, client.InNamespace(cluster().Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(secrets.Items) != 1 || string(secrets.Items[0].Data[proxyAuthKey]) != "user:p%40ss%3Aword" {
		t.Errorf("the Secret the node's file comes from: %+v", secrets.Items)
	}

	got = patched(`{"kind":"TalosConfigTemplate","spec":{"template":{"spec":{"strategicPatches":["{\"machine\":{\"env\":{\"HTTPS_PROXY\":\"http://proxy.example.org:3128\"}}}"]}}}}`)
	if !strings.Contains(got, credentialedProxy) {
		t.Errorf("a Talos node: %s", got)
	}
}
