package ui

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// A management cluster without a control-plane provider serves none of its kinds. The health read
// carries on without that object instead of failing the control-plane section.
func TestReadControlPlaneSkipsAKindNoProviderServes(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	kube := ctrlfake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(meta.NewDefaultRESTMapper(nil)).Build()
	c := &clusterv1.Cluster{}
	c.Namespace, c.Name = "default", "one"
	c.Spec.ControlPlaneRef = clusterv1.ContractVersionedObjectReference{
		APIGroup: "controlplane.cluster.x-k8s.io", Kind: "RKE2ControlPlane", Name: "one-control-plane",
	}
	m := readManagement(t.Context(), kube, c)
	if m.controlPlaneErr != nil || m.controlPlane != nil {
		t.Errorf("control plane read as %v, %v, want neither", m.controlPlane, m.controlPlaneErr)
	}
	if got := m.failures(); len(got) != 0 {
		t.Errorf("failed reads %v, want none", got)
	}
}

func testRelease(ready, status string, since time.Time, removing *time.Time) unstructured.Unstructured {
	u := unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"releaseName": "headlamp", "version": "1.0.0"},
		"status": map[string]any{"status": status, "conditions": []any{map[string]any{
			"type": "Ready", "status": ready, "message": "chart not found", "lastTransitionTime": since.Format(time.RFC3339),
		}}},
	}}
	u.SetName("one-headlamp-r1")
	if removing != nil {
		ts := metav1.NewTime(*removing)
		u.SetDeletionTimestamp(&ts)
	}
	return u
}

func addonItems(releases ...unstructured.Unstructured) []attentionView {
	var a attention
	c := &clusterv1.Cluster{}
	c.Name = "one"
	addonsSection(c, &managementRead{releases: releases}, healthNow, &a)
	return a
}

var healthNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func TestAddonRemovedForLongWarnsWithTheHint(t *testing.T) {
	t.Parallel()
	young, old := healthNow.Add(-time.Minute), healthNow.Add(-20*time.Minute)
	got := addonItems(testRelease("True", "deployed", old, &young))
	if len(got) != 1 || got[0].What != "Add-on headlamp being removed" || got[0].Severity != severityProgress {
		t.Errorf("a removal of a minute: %+v, want progress", got)
	}
	got = addonItems(testRelease("True", "deployed", old, &old))
	if len(got) != 1 || got[0].Severity != severityWarning || !strings.Contains(got[0].Message, "kubectl describe helmreleaseproxy one-headlamp-r1") {
		t.Errorf("a removal of 20 minutes: %+v, want a warning naming kubectl describe", got)
	}
}

func TestAddonNeverStartingWarnsAfterFifteenMinutes(t *testing.T) {
	t.Parallel()
	got := addonItems(testRelease("False", "pending-install", healthNow.Add(-5*time.Minute), nil))
	if len(got) != 1 || got[0].Severity != severityProgress {
		t.Errorf("five minutes: %+v, want progress", got)
	}
	got = addonItems(testRelease("False", "pending-install", healthNow.Add(-16*time.Minute), nil))
	if len(got) != 1 || got[0].Severity != severityWarning || !strings.Contains(got[0].Message, "Retries by itself") ||
		!strings.Contains(got[0].Message, "kubectl describe helmreleaseproxy one-headlamp-r1") {
		t.Errorf("sixteen minutes: %+v, want a warning with the hint", got)
	}
}

func TestAddonFailedRowNamesTheCommand(t *testing.T) {
	t.Parallel()
	got := addonItems(testRelease("False", "failed", healthNow.Add(-time.Minute), nil))
	if len(got) != 1 || got[0].Severity != severityError || !strings.Contains(got[0].Message, "kubectl describe helmreleaseproxy one-headlamp-r1") {
		t.Errorf("a failed release: %+v, want the hint", got)
	}
}

func TestClusterResourcesNotAppliedWarnsAfterFiveMinutes(t *testing.T) {
	t.Parallel()
	set := func(since time.Time) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ResourcesApplied", "status": "False", "message": "applying Secret one-calico failed", "lastTransitionTime": since.Format(time.RFC3339),
		}}}}}
	}
	var a attention
	resourcesAttention(set(healthNow.Add(-2*time.Minute)), healthNow, &a)
	if len(a) != 0 {
		t.Errorf("two minutes: %+v, want nothing", a)
	}
	resourcesAttention(set(healthNow.Add(-6*time.Minute)), healthNow, &a)
	if len(a) != 1 || a[0].Severity != severityWarning || a[0].Message != "applying Secret one-calico failed" || a[0].What != "Cluster resources not applied" {
		t.Errorf("six minutes: %+v, want a warning with the message", a)
	}
	a = nil
	resourcesAttention(nil, healthNow, &a)
	if len(a) != 0 {
		t.Errorf("no resource set: %+v", a)
	}
}
