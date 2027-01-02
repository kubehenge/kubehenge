package ui

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const longReason = "Helm upgrade failed: post-upgrade hooks failed: 1 error occurred: job headlamp-migrate failed: BackoffLimitExceeded, " +
	"the pod was OOMKilled three times with a limit of 128Mi, see the events of namespace headlamp"

func storedPlugin(t *testing.T, name string, spec *provisioner.PluginSpec, status *provisioner.PluginStatus) *unstructured.Unstructured {
	t.Helper()
	p := &provisioner.Plugin{
		Metadata: metav1.ObjectMeta{Name: "kubehenge." + name, Namespace: "kubehenge-system"}, Spec: *spec, Status: *status,
	}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(p)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: object}
	u.SetGroupVersionKind(provisioner.PluginGVK)
	return u
}

func usingHeadlamp(name, version string) []client.Object {
	c := cluster("default", name)
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableOf("headlamp", `{"enabled":true}`))
	proxy := &unstructured.Unstructured{}
	proxy.SetAPIVersion("addons.cluster.x-k8s.io/v1alpha1")
	proxy.SetKind("HelmChartProxy")
	proxy.SetNamespace("default")
	proxy.SetName(name + "-headlamp")
	proxy.SetAnnotations(map[string]string{"kubehenge.dev/plugin-version": version})
	return []client.Object{c, proxy}
}

func shownPlugins(t *testing.T, b *browser) pluginsView {
	t.Helper()
	rec := b.do(http.MethodGet, "/api/plugins", "")
	expect(t, rec, http.StatusOK)
	var v pluginsView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func stoppedHeadlamp(t *testing.T) *harness {
	t.Helper()
	objects := append(usingHeadlamp("one", "1.0.0"), usingHeadlamp("two", "0.9.0")...)
	objects = append(objects, storedPlugin(t, "headlamp", &provisioner.PluginSpec{}, &provisioner.PluginStatus{
		Version: "1.0.0", Previous: "0.9.0", Candidate: "1.1.0", Step: provisioner.PluginStepHeld,
		Held: []provisioner.PluginHold{{Version: "1.1.0", Cluster: "default/two", Release: "headlamp", Reason: longReason}},
	}))
	return newHarness(t, objects...)
}

func TestAStoppedPluginVersionSaysWhereAndWhy(t *testing.T) {
	t.Parallel()
	h := stoppedHeadlamp(t)
	b := h.browser()
	b.signIn("admin@pve")
	v := shownPlugins(t, b)
	p := v.Plugins[0]
	if v.Blocked != "" || p.Title != "Headlamp" || p.State != "Stopped on default/two" || p.Tone != toneError || p.On != "default/two" || v.Index != nil {
		t.Errorf("view = %+v", v)
	}
	want := []pluginClusterView{{Cluster: "default/one", Version: "1.0.0"}, {Cluster: "default/two", Version: "0.9.0"}}
	if !slices.Equal(p.Clusters, want) || len(p.Stopped) != 1 || p.Stopped[0].Reason != longReason {
		t.Errorf("clusters = %+v, stopped = %+v", p.Clusters, p.Stopped)
	}
	if !slices.Equal(p.Actions, []string{pluginRetry, pluginRollBack, pluginHold}) || p.RollBack != "1.0.0" {
		t.Errorf("actions = %v, back to %q", p.Actions, p.RollBack)
	}
	rec := b.do(http.MethodGet, "/api/clusters/default/two/health", "")
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "Headlamp 1.1.0 stopped") {
		t.Errorf("health = %s", rec.Body.String())
	}
}

func TestAPersonWithoutTheRightSeesPluginsAndCannotChangeThem(t *testing.T) {
	t.Parallel()
	h := stoppedHeadlamp(t)
	b := h.browser()
	b.signIn("viewer@pve")
	v := shownPlugins(t, b)
	p := v.Plugins[0]
	if v.Blocked == "" || p.Unseen != 1 || len(p.Clusters) != 1 || p.State != "Stopped on another cluster" || p.Stopped[0].Reason != "" {
		t.Errorf("view = %+v", v)
	}
	expect(t, b.do(http.MethodPost, "/api/plugins/headlamp/retry", ""), http.StatusForbidden)
}

func TestAPluginClaimsToBeUpToDateOnlyAfterTheIndexWasRead(t *testing.T) {
	t.Parallel()
	read := metav1.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	later := metav1.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		status provisioner.PluginStatus
		state  string
		failed bool
		look   string
	}{
		"never looked": {provisioner.PluginStatus{Version: "1.0.0"}, "Not in use", false, ""},
		"never read":   {provisioner.PluginStatus{Version: "1.0.0", Checked: &later, Look: "no such host"}, "Not in use", true, ""},
		"read before":  {provisioner.PluginStatus{Version: "1.0.0", Checked: &later, Read: &read, Look: "no such host"}, "Up to date", true, ""},
		"read":         {provisioner.PluginStatus{Version: "1.0.0", Checked: &read, Read: &read, Look: "Version 2 was refused."}, "Up to date", false, "Version 2 was refused."},
	} {
		h := newHarness(t, storedPlugin(t, "headlamp", &provisioner.PluginSpec{}, &c.status))
		b := h.browser()
		b.signIn("admin@pve")
		v := shownPlugins(t, b)
		p := v.Plugins[0]
		if p.State != c.state || p.Look != c.look || (v.Index != nil && v.Index.Failed) != c.failed {
			t.Errorf("%s: plugin = %+v, index = %+v", name, p, v.Index)
		}
		if c.failed && v.Index.Error != "no such host" {
			t.Errorf("%s: index = %+v", name, v.Index)
		}
	}
}

func TestAPluginIsHeldAndReleasedLikeTheCommandDoes(t *testing.T) {
	t.Parallel()
	h := stoppedHeadlamp(t)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do(http.MethodPost, "/api/plugins/headlamp/hold", `{"version":"1.0.0"}`), http.StatusOK)
	if p := shownPlugins(t, b).Plugins[0]; p.HeldAt != "1.0.0" || !slices.Contains(p.Actions, pluginUnhold) {
		t.Errorf("held = %+v", p)
	}
	expect(t, b.do(http.MethodPost, "/api/plugins/headlamp/unhold", ""), http.StatusOK)
	expect(t, b.do(http.MethodPost, "/api/plugins/headlamp/update", ""), http.StatusConflict)
	expect(t, b.do(http.MethodPost, "/api/plugins/headlamp/retry", ""), http.StatusOK)
	stored, err := provisioner.ReadPlugin(t.Context(), h.kube, "kubehenge-system", "kubehenge.headlamp")
	if err != nil || stored.Spec.Version != "" || stored.Metadata.Annotations[provisioner.PluginTryAnnotation] != "1.1.0" {
		t.Errorf("stored = %+v, %v", stored, err)
	}
}

func TestAPluginThatStaysOnAVersionIsNotRetried(t *testing.T) {
	t.Parallel()
	h := stoppedHeadlamp(t)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do(http.MethodPost, "/api/plugins/headlamp/hold", `{"version":"1.0.0"}`), http.StatusOK)
	if p := shownPlugins(t, b).Plugins[0]; slices.Contains(p.Actions, pluginRetry) {
		t.Errorf("actions = %v", p.Actions)
	}
	rec := b.do(http.MethodPost, "/api/plugins/headlamp/retry", "")
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "take new versions first") {
		t.Errorf("refusal = %s", rec.Body.String())
	}
}

func TestAPluginVersionThatIsNotThereIsRefusedAndShown(t *testing.T) {
	t.Parallel()
	h := newHarness(t,
		storedPlugin(t, "headlamp", &provisioner.PluginSpec{}, &provisioner.PluginStatus{Version: "1.0.0", Previous: "0.9.0"}),
		storedPlugin(t, "cert-manager", &provisioner.PluginSpec{Version: "9.9.9"}, &provisioner.PluginStatus{Version: "1.0.0"}),
	)
	b := h.browser()
	b.signIn("admin@pve")
	rec := b.do(http.MethodPost, "/api/plugins/headlamp/hold", `{"version":"9.9.9"}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "only 0.9.0, 1.0.0") {
		t.Errorf("refusal = %s", rec.Body.String())
	}
	p := shownPlugins(t, b).Plugins[0]
	if p.Name != "kubehenge.cert-manager" || p.State != "Version 9.9.9 is not there, 1.0.0 runs" || p.Tone != toneWarn {
		t.Errorf("view = %+v", p)
	}
}

func variableOf(name, raw string) clusterv1.ClusterVariable {
	v := clusterv1.ClusterVariable{Name: name}
	v.Value.Raw = []byte(raw)
	return v
}
