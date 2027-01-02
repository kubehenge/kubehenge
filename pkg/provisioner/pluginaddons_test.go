package provisioner

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

func TestPluginSettingFaults(t *testing.T) {
	t.Parallel()
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"replicas": map[string]any{"type": "integer", "minimum": 1},
		"login": map[string]any{"type": "object", "properties": map[string]any{
			"token": map[string]any{"type": "string", "x-kubehenge-secret": true},
		}},
	}}
	settings := map[string]any{"replicas": 0, "colour": "red", "login": map[string]any{"token": "Not A Name"}}
	got := PluginSettingFaults(field.NewPath("settings"), schema, settings).ToAggregate().Error()
	for _, want := range []string{"settings.replicas", "settings.colour", "is not the name of a credential"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not name %s", got, want)
		}
	}
	if faults := PluginSettingFaults(field.NewPath("settings"), schema, map[string]any{"replicas": 2}); len(faults) > 0 {
		t.Errorf("settings that fit: %v", faults)
	}
}

func outsideFile(name, release string) []byte {
	return []byte(`apiVersion: kubehenge.dev/v1beta1
kind: PluginFile
name: ` + name + `
version: 1.0.0
requires: ">=0.9.0"
title: Web
description: A web server.
license: Apache-2.0
addon:
  charts:
    - release: ` + release + `
      namespace: web
      repository: oci://registry.example.com/charts
      chart: web
      version: 1.0.0@sha256:` + strings.Repeat("a", 64) + `
      values: {replicas: 1, image: {tag: fixed}}
  settings:
    type: object
    properties:
      replicas: {type: integer}
`)
}

// install stores a signed plugin file and its Plugin object, as the interface and the CLI do.
func (w *pluginWorld) install(name, release string) *corev1.ConfigMap {
	w.t.Helper()
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		w.t.Fatal(err)
	}
	obj := &Plugin{
		Metadata: metav1.ObjectMeta{Name: name, Namespace: w.p.R.ClassNamespace},
		Spec:     PluginSpec{PublicKey: base64.StdEncoding.EncodeToString(public)},
	}
	u, err := obj.unstructured()
	if err != nil {
		w.t.Fatal(err)
	}
	raw := outsideFile(name, release)
	cm := &corev1.ConfigMap{
		Name: "file-" + release, Namespace: PluginFilesNamespace(w.p.R.ClassNamespace), Labels: map[string]string{pluginFileLabel: name},
		Data: map[string]string{pluginFileKey: string(raw), pluginSigKey: plugin.Sign(raw, key)},
	}
	for _, o := range []client.Object{u, cm} {
		if err := w.kube.Create(context.Background(), o); err != nil {
			w.t.Fatal(err)
		}
	}
	return cm
}

func (w *pluginWorld) apply(c *clusterv1.Cluster) []*unstructured.Unstructured {
	w.t.Helper()
	ctx := context.Background()
	addons, err := addonsOf(c)
	if err != nil {
		w.t.Fatal(err)
	}
	addons.plugins = map[string]pluginRelease{}
	proxies, err := w.p.R.pluginProxies(ctx, c, &addons)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, proxy := range proxies {
		if err = client.IgnoreAlreadyExists(w.kube.Create(ctx, proxy.DeepCopy())); err != nil {
			w.t.Fatal(err)
		}
	}
	if _, err = w.p.R.removePlugins(ctx, c, addons.Outside); err != nil {
		w.t.Fatal(err)
	}
	have, err := outsideReleases(ctx, w.kube, c, "acme.web")
	if err != nil {
		w.t.Fatal(err)
	}
	return have
}

func TestAPluginIsInstalledByNameAndRemovedOnlyByTakingItsKeyOut(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "east")
	w.p.R.Plugins = w.p
	file := w.install("acme.web", "web")
	w.pass()
	c := w.cluster("east")
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables,
		variableJSON(PluginsVariable, `{"acme.web":{"settings":{"replicas":3}}}`))

	have := w.apply(c)
	if len(have) != 1 || have[0].GetName() != "east.web" {
		t.Fatalf("releases: %v", have)
	}
	values, _, _ := unstructured.NestedString(have[0].Object, "spec", "valuesTemplate")
	for _, want := range []string{"replicas: 3", "tag: fixed", "clusterName: east", "storageClass: proxmox"} {
		if !strings.Contains(values, want) {
			t.Errorf("values lack %q: %s", want, values)
		}
	}

	if err := w.kube.Delete(context.Background(), file); err != nil {
		t.Fatal(err)
	}
	if have = w.apply(c); len(have) != 1 {
		t.Fatalf("a deleted file removed the release: %v", have)
	}
	c.Spec.Topology.Variables = c.Spec.Topology.Variables[:len(c.Spec.Topology.Variables)-1]
	if have = w.apply(c); len(have) != 0 {
		t.Fatalf("the key was taken out, but these stay: %v", have)
	}
}

func TestAPluginThatWantsAReservedReleaseIsRefused(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "east")
	w.install("acme.web", "cert-manager")
	old := w.cluster("east")
	c := old.DeepCopy()
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableJSON(PluginsVariable, `{"acme.web":{}}`))
	v := &ClusterValidator{Hooks: &Hooks{Plugins: w.p}}

	got := v.validatePlugins(context.Background(), old, c).ToAggregate()
	if got == nil || !strings.Contains(got.Error(), "cert-manager is reserved") {
		t.Fatalf("refusal: %v", got)
	}
	if errs := v.validatePlugins(context.Background(), c, c); len(errs) > 0 {
		t.Errorf("an entry the cluster already had holds up its other changes: %v", errs)
	}
}

// Installed releases are found by their name, so neither form may change.
func TestReleaseObjectNamesStay(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{Name: "east"}
	official, err := chartProxyObjects(c, []chartProxy{{suffix: certManagerAddon}}, ChartMirrors{})
	if err != nil {
		t.Fatal(err)
	}
	if got := official[0].GetName(); got != "east-cert-manager" {
		t.Errorf("an official add-on's release: %s", got)
	}
	if got := pluginProxyName("east", "web"); got != "east.web" {
		t.Errorf("an outside plugin's release: %s", got)
	}
}

func TestAReleaseStaysWithItsPlugin(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "east")
	w.p.R.Plugins = w.p
	first := w.install("acme.web", "web")
	w.pass()
	c := w.cluster("east")
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableJSON(PluginsVariable, `{"acme.web":{}}`))
	w.apply(c)
	if err := w.kube.Delete(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	second := w.install("acme.copy", "web")
	w.pass()
	c.Spec.Topology.Variables[len(c.Spec.Topology.Variables)-1] = variableJSON(PluginsVariable, `{"acme.web":{},"acme.copy":{}}`)
	addons, err := addonsOf(c)
	if err != nil {
		t.Fatal(err)
	}
	addons.plugins = map[string]pluginRelease{}
	proxies, err := w.p.R.pluginProxies(context.Background(), c, &addons)
	if err != nil || len(proxies) != 0 {
		t.Fatalf("%s takes the release: %v, %v", second.Name, proxies, err)
	}
}

func TestAStoredCredentialReachesThePluginsNamespaces(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "east")
	c := w.cluster("east")
	workload := pluginKube(t, nil)
	w.p.R.Remotes = &Remotes{byCluster: map[string]remote{remoteKey(c): {client: workload, until: time.Now().Add(time.Hour)}}}
	stored := &corev1.Secret{
		Name: CredentialName("east", "plugin-login"), Namespace: c.Namespace, Labels: map[string]string{CredentialLabel: "plugin-login"},
		Type: CredentialType, Data: map[string][]byte{"token": []byte("first")},
	}
	if err := w.kube.Create(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	chosen := &chosenPlugin{
		addon:    &plugin.Addon{Charts: []plugin.Chart{{Namespace: "web"}}, Settings: map[string]any{"properties": map[string]any{"login": map[string]any{storedKeyword: true}}}},
		settings: map[string]any{"login": "login"},
	}
	for _, want := range []string{"first", "second"} {
		stored.Data["token"] = []byte(want)
		if err := w.kube.Update(context.Background(), stored); err != nil {
			t.Fatal(err)
		}
		if waits, err := w.p.R.copyPluginSecrets(context.Background(), c, chosen); waits != "" || err != nil {
			t.Fatal(waits, err)
		}
		got := &corev1.Secret{}
		if err := workload.Get(context.Background(), client.ObjectKey{Namespace: "web", Name: "login"}, got); err != nil {
			t.Fatal(err)
		}
		if string(got.Data["token"]) != want {
			t.Errorf("the cluster holds %q, want %q", got.Data["token"], want)
		}
	}
}
