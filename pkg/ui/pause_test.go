package ui

import (
	"encoding/json"
	"net/http"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A plan of more control planes shows them as the cluster's, though its status still counts the
// machines it has.
func TestPlanShowsTheControlPlanesAsked(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	three := int32(3)
	c.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{DesiredReplicas: &three}
	h := newHarness(t, c)
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("POST", "/api/clusters/default/one/plan", `{"controlPlaneReplicas":5}`)
	expect(t, rec, http.StatusOK)
	var plan planView
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Cluster.ControlPlane.Desired != 5 {
		t.Errorf("the planned control planes = %d, want 5", plan.Cluster.ControlPlane.Desired)
	}
}

// A cluster is paused and resumed through a change, as the interface and the CLI send it.
func TestChangePausesAndResumesACluster(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"))
	b := h.browser()
	b.signIn("dev@pve")
	paused := func() bool {
		got := &clusterv1.Cluster{}
		if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "one"}, got); err != nil {
			t.Fatal(err)
		}
		return got.Spec.Paused != nil && *got.Spec.Paused
	}
	rec := b.do("POST", "/api/clusters/default/one/plan", `{"paused":true}`)
	expect(t, rec, http.StatusOK)
	var plan planView
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0] != (plannedChange{Setting: settingPaused, Effect: effectNone}) || !plan.Cluster.Paused {
		t.Errorf("plan = %+v, want a pause that replaces no machine", plan)
	}
	if paused() {
		t.Fatal("the plan paused the cluster")
	}
	expect(t, b.do("PATCH", "/api/clusters/default/one", `{"paused":true}`), http.StatusOK)
	if !paused() {
		t.Error("the cluster is not paused")
	}
	expect(t, b.do("PATCH", "/api/clusters/default/one", `{"paused":false}`), http.StatusOK)
	if paused() {
		t.Error("the cluster is still paused")
	}
}
