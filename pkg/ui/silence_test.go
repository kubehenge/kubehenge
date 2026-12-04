package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func annotationOf(t *testing.T, h *harness, obj client.Object) (string, bool) {
	t.Helper()
	if err := h.kube.Get(context.Background(), client.ObjectKeyFromObject(obj), obj); err != nil {
		t.Fatal(err)
	}
	value, ok := obj.GetAnnotations()[provisioner.SilenceAnnotation]
	return value, ok
}

func TestSilencingNeedsTheRightToChangeAndIsCheckedHere(t *testing.T) {
	t.Parallel()
	one := cluster("default", "one")
	machine := clusterMachine("one", "one-cp-1")
	h := newHarness(t, one, cluster("default", "two"), machine)
	const path = "/api/clusters/default/one/silence"
	in := func(d time.Duration) string {
		return fmt.Sprintf(`{"until":%q}`, h.clock.Add(d).Format(time.RFC3339))
	}

	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("PUT", path, in(time.Hour)), http.StatusForbidden)

	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("PUT", path, in(time.Hour)), http.StatusNoContent)
	want := h.clock.Add(time.Hour).Format(time.RFC3339)
	if got, _ := annotationOf(t, h, one); got != want {
		t.Errorf("annotation %q, want %q", got, want)
	}

	for name, body := range map[string]string{
		"more than seven days": in(8 * 24 * time.Hour),
		"no change running":    `{"change":true}`,
		"nothing":              `{}`,
		"both":                 fmt.Sprintf(`{"change":true,"until":%q}`, h.clock.Add(time.Hour).Format(time.RFC3339)),
	} {
		rec := dev.do("PUT", path, body)
		expect(t, rec, http.StatusUnprocessableEntity)
		if got, _ := annotationOf(t, h, one); got != want {
			t.Errorf("%s changed the silence to %q", name, got)
		}
	}

	expect(t, dev.do("DELETE", path, ""), http.StatusNoContent)
	if _, ok := annotationOf(t, h, one); ok {
		t.Error("the silence stays after unsilencing")
	}

	// A machine's node, reached only through its own cluster.
	expect(t, dev.do("PUT", "/api/clusters/default/one/machines/one-cp-1/silence", in(time.Hour)), http.StatusNoContent)
	if _, ok := annotationOf(t, h, machine); !ok {
		t.Error("the machine is not silenced")
	}
	expect(t, dev.do("PUT", "/api/clusters/default/two/machines/one-cp-1/silence", in(time.Hour)), http.StatusNotFound)
	expect(t, dev.do("DELETE", "/api/clusters/default/one/machines/one-cp-1/silence", ""), http.StatusNoContent)
	if _, ok := annotationOf(t, h, machine); ok {
		t.Error("the machine stays silenced")
	}
}

func TestSilencingForTheChangeNeedsOneRunning(t *testing.T) {
	t.Parallel()
	one := cluster("default", "one")
	leaving := clusterMachine("one", "one-cp-1")
	leaving.Finalizers = []string{"example.org/hold"}
	h := newHarness(t, one, leaving)
	dev := h.browser()
	dev.signIn("dev@pve")
	if err := h.kube.Delete(context.Background(), leaving); err != nil {
		t.Fatal(err)
	}
	expect(t, dev.do("PUT", "/api/clusters/default/one/silence", `{"change":true}`), http.StatusNoContent)
	if got, _ := annotationOf(t, h, one); got != provisioner.SilenceChange {
		t.Errorf("annotation %q", got)
	}
	rec := dev.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	var v clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Silenced == nil || !v.Silenced.Change || !v.Changing {
		t.Errorf("the cluster says silenced %+v, changing %v", v.Silenced, v.Changing)
	}
}

func attentionOf(machine string) attentionView {
	return attentionView{Severity: severityError, Section: sectionNodes, What: "Node " + machine + " is not ready", Machine: machine}
}

func TestSilencedItemsStayButCountForNothing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	c := cluster("default", "one")
	m := clusterMachine("one", "one-w-1")
	m.Annotations = map[string]string{provisioner.SilenceAnnotation: now.Add(time.Hour).Format(time.RFC3339)}
	other := clusterMachine("one", "one-w-2")
	sil := silencesOf(c, []clusterv1.Machine{*m, *other}, now)

	v := healthView{
		Verdict:   verdictDegraded,
		Attention: []attentionView{attentionOf("one-w-1"), attentionOf("one-w-2")},
		Nodes:     section[nodeView]{Items: []nodeView{{Name: "n1", Machine: "one-w-1"}, {Name: "n2", Machine: "one-w-2"}}},
	}
	sil.apply(c, &v)
	if len(v.Attention) != 2 || v.Attention[0].Machine != "one-w-2" || v.Attention[1].Silenced == nil {
		t.Fatalf("attention %+v", v.Attention)
	}
	if v.Verdict != verdictDegraded {
		t.Errorf("the other node's fault no longer counts: %s", v.Verdict)
	}
	if v.Nodes.Items[0].Silenced == nil || v.Nodes.Items[1].Silenced != nil {
		t.Errorf("nodes %+v", v.Nodes.Items)
	}
	fleet := summed(c, &v)
	if len(fleet.Attention) != 1 || fleet.More != 0 || fleet.Problems != 1 {
		t.Errorf("the fleet carries %+v, more %d, problems %d", fleet.Attention, fleet.More, fleet.Problems)
	}

	// Only the silenced node is unwell: the cluster is healthy.
	v = healthView{Verdict: verdictDegraded, Attention: []attentionView{attentionOf("one-w-1")}}
	sil.apply(c, &v)
	if v.Verdict != verdictHealthy || len(v.Attention) != 1 {
		t.Errorf("verdict %s, attention %+v", v.Verdict, v.Attention)
	}

	// A silence that ended counts for nothing.
	if s := silencesOf(c, []clusterv1.Machine{*m}, now.Add(2*time.Hour)); !s.none() {
		t.Errorf("an ended silence is still on: %+v", s)
	}

	// The whole cluster, unreachable included.
	c.Annotations = map[string]string{provisioner.SilenceAnnotation: now.Add(time.Hour).Format(time.RFC3339)}
	v = healthView{Verdict: verdictUnreachable, unreachable: true, Attention: []attentionView{{Severity: severityError, Section: sectionPods, What: "x"}}}
	silencesOf(c, nil, now).apply(c, &v)
	if v.Verdict != verdictHealthy || v.Attention[0].Silenced == nil {
		t.Errorf("a silenced cluster: %s %+v", v.Verdict, v.Attention)
	}
}

func TestAutomaticSilenceCoversTheMachinesOfAChangeRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	c := cluster("default", "one")
	leaving := clusterMachine("one", "one-cp-1")
	leaving.Status.NodeRef.Name = "node-1"
	leaving.Finalizers, leaving.DeletionTimestamp = []string{"x"}, &metav1.Time{Time: now.Add(-time.Minute)}
	steady := clusterMachine("one", "one-cp-2")
	got := silencesOf(c, []clusterv1.Machine{*leaving, *steady}, now)
	if got.machines["one-cp-1"] == nil || !got.machines["one-cp-1"].Auto || got.machines["one-cp-2"] != nil {
		t.Errorf("silences %+v", got.machines)
	}
	c.Annotations = map[string]string{provisioner.AutoSilenceAnnotation: "false"}
	if got := silencesOf(c, []clusterv1.Machine{*leaving}, now); !got.none() {
		t.Errorf("silenced against the opt-out: %+v", got.machines)
	}
}

func TestSilencedAlertsAreListedButCountForNothing(t *testing.T) {
	t.Parallel()
	alert := func(name, silencedBy string) alertmanagerAlert {
		a := alertmanagerAlert{Labels: map[string]string{"alertname": name, "severity": "critical"}}
		if silencedBy != "" {
			a.Status.SilencedBy = []string{silencedBy}
		}
		return a
	}
	wl := &workloadRead{alerts: []alertmanagerAlert{alert("KubeNodeNotReady", "s1"), alert("KubePodCrashLooping", "")}}
	var a attention
	got := alertsSection(wl, &a)
	if len(got.Items) != 2 || got.Items[0].Silenced || !got.Items[1].Silenced {
		t.Errorf("alerts %+v", got.Items)
	}
	if len(a) != 1 || !strings.Contains(a[0].What, "Pod crash looping") {
		t.Errorf("needing attention %+v", a)
	}
}
