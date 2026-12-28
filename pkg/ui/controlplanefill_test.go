package ui

import (
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func cpMachine(version string, conds ...metav1.Condition) clusterv1.Machine {
	var m clusterv1.Machine
	m.Labels = map[string]string{clusterv1.MachineControlPlaneLabel: ""}
	m.Spec.Version = version
	m.Status.Conditions = conds
	return m
}

func cond(t string, s metav1.ConditionStatus) metav1.Condition {
	return metav1.Condition{Type: t, Status: s, Reason: "r"}
}

func k3sCluster() *clusterv1.Cluster {
	c := &clusterv1.Cluster{}
	c.Spec.Topology.Version = "v1.37.2+k3s1"
	c.Spec.ControlPlaneRef.Kind = k3sControlPlaneKind
	// What Cluster API writes for a provider on the older contract: 0 available, as seen on k3s.
	c.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{
		DesiredReplicas: ptr.To[int32](1), ReadyReplicas: ptr.To[int32](1), AvailableReplicas: ptr.To[int32](0),
	}
	c.Status.Conditions = []metav1.Condition{
		cond(clusterv1.ClusterControlPlaneMachinesUpToDateCondition, metav1.ConditionUnknown),
		cond(clusterv1.ClusterAvailableCondition, metav1.ConditionTrue),
	}
	return c
}

func viewOfCluster(c *clusterv1.Cluster) clusterView {
	s := &Server{}
	return s.view(c, "", nil, managedNamespaces{})
}

func conditionTypes(v *clusterView) []string {
	out := make([]string, 0, len(v.Conditions))
	for _, x := range v.Conditions {
		out = append(out, x.Type)
	}
	return out
}

func TestFillControlPlaneForAProviderThatLeavesFiguresOut(t *testing.T) {
	t.Parallel()
	c := k3sCluster()
	v := viewOfCluster(c)
	machines := []clusterv1.Machine{cpMachine("v1.37.2+k3s1",
		cond(clusterv1.MachineReadyCondition, metav1.ConditionTrue), cond(clusterv1.MachineAvailableCondition, metav1.ConditionTrue))}
	fillControlPlane(c, &v, machines)
	if got := v.ControlPlane; got.Desired != 1 || got.Ready != 1 || got.Available != 1 || got.UpToDate != 1 {
		t.Fatalf("control plane = %+v, want one of everything", got)
	}
	for _, x := range conditionTypes(&v) {
		if x == clusterv1.ClusterControlPlaneMachinesUpToDateCondition {
			t.Fatalf("the Unknown UpToDate of a provider that reports none is still listed: %v", conditionTypes(&v))
		}
	}
}

func TestFillControlPlaneCountsOnlyWhatMachinesSay(t *testing.T) {
	t.Parallel()
	c := k3sCluster()
	v := viewOfCluster(c)
	machines := []clusterv1.Machine{
		cpMachine("v1.36.0+k3s1", cond(clusterv1.MachineReadyCondition, metav1.ConditionTrue), cond(clusterv1.MachineAvailableCondition, metav1.ConditionFalse)),
		{},
	}
	fillControlPlane(c, &v, machines)
	if got := v.ControlPlane; got.Available != 0 || got.UpToDate != 0 {
		t.Fatalf("control plane = %+v, want none available nor up to date on an older version", got)
	}
}

// The k3s provider leaves a zero out, so the Cluster's figures stay at the last ones seen.
func TestFillControlPlaneCountsAK3sControlPlaneFromItsMachines(t *testing.T) {
	t.Parallel()
	ready := []metav1.Condition{
		cond(clusterv1.MachineReadyCondition, metav1.ConditionTrue),
		cond(clusterv1.MachineAvailableCondition, metav1.ConditionTrue), cond(clusterv1.MachineUpToDateCondition, metav1.ConditionTrue),
	}
	rolling := []metav1.Condition{
		cond(clusterv1.MachineReadyCondition, metav1.ConditionFalse),
		cond(clusterv1.MachineUpToDateCondition, metav1.ConditionFalse),
	}
	for name, tc := range map[string]struct {
		available, upToDate int32
		machine             []metav1.Condition
		want                replicasView
	}{
		"stale zero": {available: 0, upToDate: 1, machine: ready, want: replicasView{Desired: 1, Ready: 1, Available: 1, UpToDate: 1}},
		"stale one":  {available: 1, upToDate: 1, machine: rolling, want: replicasView{Desired: 1}},
	} {
		c := k3sCluster()
		c.Status.ControlPlane.AvailableReplicas, c.Status.ControlPlane.UpToDateReplicas = &tc.available, &tc.upToDate
		if !needsMachines(c) {
			t.Errorf("%s: the Machines are not read", name)
		}
		v := viewOfCluster(c)
		fillControlPlane(c, &v, []clusterv1.Machine{cpMachine("v1.37.2+k3s1", tc.machine...)})
		if v.ControlPlane != tc.want {
			t.Errorf("%s: control plane = %+v, want %+v", name, v.ControlPlane, tc.want)
		}
	}
}

func TestFillControlPlaneKeepsAReportingControlPlane(t *testing.T) {
	t.Parallel()
	c := k3sCluster()
	c.Spec.ControlPlaneRef.Kind = "KubeadmControlPlane"
	c.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{
		DesiredReplicas: ptr.To[int32](3), ReadyReplicas: ptr.To[int32](2), AvailableReplicas: ptr.To[int32](2), UpToDateReplicas: ptr.To[int32](1),
	}
	v := viewOfCluster(c)
	machines := []clusterv1.Machine{cpMachine("v1.37.2+k3s1", cond(clusterv1.MachineReadyCondition, metav1.ConditionTrue),
		cond(clusterv1.MachineAvailableCondition, metav1.ConditionTrue), cond(clusterv1.MachineUpToDateCondition, metav1.ConditionTrue))}
	fillControlPlane(c, &v, machines)
	if got := v.ControlPlane; got.Ready != 2 || got.Available != 2 || got.UpToDate != 1 {
		t.Fatalf("control plane = %+v, want its own 2, 2 and 1", got)
	}
}

func TestFillControlPlaneKeepsAnyOtherUnknown(t *testing.T) {
	t.Parallel()
	// A Machine that reports UpToDate: the provider reports, so its Unknown stays.
	c := k3sCluster()
	v := viewOfCluster(c)
	fillControlPlane(c, &v, []clusterv1.Machine{cpMachine("v1", cond(clusterv1.MachineUpToDateCondition, metav1.ConditionUnknown))})
	if !slices.Contains(conditionTypes(&v), clusterv1.ClusterControlPlaneMachinesUpToDateCondition) {
		t.Fatalf("the condition left out while a Machine reports UpToDate: %v", conditionTypes(&v))
	}
	// Another condition Unknown stays too.
	c = k3sCluster()
	c.Status.Conditions = append(c.Status.Conditions, cond(clusterv1.ClusterWorkersAvailableCondition, metav1.ConditionUnknown))
	v = viewOfCluster(c)
	fillControlPlane(c, &v, []clusterv1.Machine{cpMachine("v1")})
	if !slices.Contains(conditionTypes(&v), clusterv1.ClusterWorkersAvailableCondition) {
		t.Fatalf("another Unknown left out: %v", conditionTypes(&v))
	}
	// No control-plane Machine at all says nothing of why.
	c = k3sCluster()
	v = viewOfCluster(c)
	fillControlPlane(c, &v, nil)
	if !slices.Contains(conditionTypes(&v), clusterv1.ClusterControlPlaneMachinesUpToDateCondition) {
		t.Fatalf("the condition left out with no Machine: %v", conditionTypes(&v))
	}
}
