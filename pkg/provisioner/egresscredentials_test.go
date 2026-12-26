package provisioner

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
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

	got := patched(`{"kind":"RKE2ConfigTemplate","spec":{"template":{"spec":{"files":[{"path":"/etc/kubehenge/node-site.sh"}]}}}}`)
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
