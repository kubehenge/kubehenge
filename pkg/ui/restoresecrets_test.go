package ui

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func secretsRequest(t *testing.T, spec string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestOnlyTheMissingSpecSecretsOfAClusterAreRestored(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	managementWithTarget(t, h)
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	h.accounts.grants["viewer@pve"]["/pool/kubehenge/default.web"] = []string{"VM.Audit"}
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	setUpBackups(t, admin)
	ctx := t.Context()
	for name, value := range controllerSecrets {
		s := &corev1.Secret{Namespace: "default", Name: name, Data: map[string][]byte{"value": []byte(value)}}
		if err := h.kube.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	h.server.storeSpecsOnce(ctx, map[string]string{})
	rec := dev.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	spec := rec.Body.String()
	const path = "/api/clusters/default/web/secrets"

	key := func(name string) client.ObjectKey { return client.ObjectKey{Namespace: "default", Name: name} }
	lost, kept := &corev1.Secret{}, &corev1.Secret{}
	if err := h.kube.Get(ctx, key("web-backup-keys"), lost); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.Delete(ctx, lost); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.Get(ctx, key("web-gitops"), kept); err != nil {
		t.Fatal(err)
	}
	kept.Data["value"] = []byte("changed-since")
	if err := h.kube.Update(ctx, kept); err != nil {
		t.Fatal(err)
	}
	before := &clusterv1.Cluster{}
	if err := h.kube.Get(ctx, key("web"), before); err != nil {
		t.Fatal(err)
	}

	expect(t, viewer.do("POST", path, secretsRequest(t, spec)), http.StatusForbidden)
	wrong := sealedValue.ReplaceAllString(spec, provisioner.SealedSecretAnnotation+": "+base64.StdEncoding.EncodeToString([]byte("another key's")))
	expect(t, dev.do("POST", path, secretsRequest(t, wrong)), http.StatusUnprocessableEntity)
	if err := h.kube.Get(ctx, key("web-backup-keys"), &corev1.Secret{}); err == nil {
		t.Fatal("a refused request restored the Secret")
	}

	rec = dev.do("POST", path, secretsRequest(t, spec))
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "web-backup-keys") || strings.Contains(rec.Body.String(), "web-gitops") {
		t.Errorf("restored %s", rec.Body)
	}
	got := &corev1.Secret{}
	if err := h.kube.Get(ctx, key("web-backup-keys"), got); err != nil {
		t.Fatal(err)
	}
	if string(got.Data["value"]) != "backup-keys-value" {
		t.Errorf("restored %v", got.Data)
	}
	if err := h.kube.Get(ctx, key("web-gitops"), got); err != nil {
		t.Fatal(err)
	}
	if string(got.Data["value"]) != "changed-since" {
		t.Errorf("an existing Secret was replaced: %v", got.Data)
	}
	after := &clusterv1.Cluster{}
	if err := h.kube.Get(ctx, key("web"), after); err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion {
		t.Error("the Cluster was changed")
	}
}

func TestARebuiltClusterGetsItsLogOutputsCredentialsBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	managementWithTarget(t, h)
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	setUpBackups(t, admin)
	ctx := t.Context()
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{Name: "logs"})
	if err := h.kube.Update(ctx, class); err != nil {
		t.Fatal(err)
	}
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	logs, err := json.Marshal(map[string]any{"enabled": true, "outputs": []provisioner.LogOutput{
		{Name: "siem", Kind: "loki", Endpoint: "https://logs.example.com/loki/api/v1/push", Auth: "bearer"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: "logs", Value: apiextensionsv1.JSON{Raw: logs}})
	if err = h.kube.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	expect(t, admin.do("PUT", "/api/clusters/default/web/credentials/log-siem", `{"values":{"token":"log-token-value"}}`), http.StatusOK)
	h.server.storeSpecsOnce(ctx, map[string]string{})
	rec := dev.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	spec := rec.Body.String()

	cleanWeb(t, h, []string{"web.log-siem"})
	expect(t, dev.do("POST", "/api/cluster-specs", specRequest(t, spec, false)), http.StatusCreated)
	got := &corev1.Secret{}
	if err = h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: "web.log-siem"}, got); err != nil {
		t.Fatalf("the credential was not restored: %v", err)
	}
	if string(got.Data["token"]) != "log-token-value" || got.Type != provisioner.CredentialType {
		t.Errorf("restored %s %v", got.Type, got.Data)
	}
}
