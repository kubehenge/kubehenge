package ui

import (
	"testing"

	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestAPreviewCountsTheMachinesAPlanReplaces(t *testing.T) {
	t.Parallel()
	cluster := func(workers int32, pools ...string) *clusterv1.Cluster {
		c := &clusterv1.Cluster{}
		c.Spec.Topology.ControlPlane.Replicas = ptr.To[int32](3)
		for _, name := range pools {
			c.Spec.Topology.Workers.MachineDeployments = append(c.Spec.Topology.Workers.MachineDeployments,
				clusterv1.MachineDeploymentTopology{Name: name, Replicas: ptr.To(workers)})
		}
		return c
	}
	autoscaled := cluster(2, "a")
	autoscaled.Spec.Topology.Workers.MachineDeployments[0].Replicas = nil
	for _, test := range []struct {
		name          string
		before, after *clusterv1.Cluster
		plan          []plannedChange
		want          preview
	}{
		{
			"version", cluster(2, "a", "b"), cluster(2, "a", "b"),
			[]plannedChange{{Setting: settingVersion, Effect: effectAll}},
			preview{Effect: effectAll, Replaced: 7},
		},
		{
			"workers", cluster(2, "a", "b"), cluster(2, "a", "b"),
			[]plannedChange{{Setting: "nodeOS", Effect: effectWorkers}},
			preview{Effect: effectWorkers, Replaced: 4},
		},
		{
			"scaled", cluster(2, "a"), cluster(5, "a"),
			[]plannedChange{{Setting: settingWorkerPools, Effect: effectScales}},
			preview{Effect: effectScales, Added: 3},
		},
		{
			"autoscaled", autoscaled, autoscaled,
			[]plannedChange{{Setting: "nodeOS", Effect: effectWorkers}},
			preview{Effect: effectWorkers},
		},
		{
			"nothing", cluster(2, "a"), cluster(2, "a"),
			[]plannedChange{{Setting: "logs", Effect: effectNone}},
			preview{Effect: effectNone},
		},
	} {
		var p preview
		p.machineEffect(&changed{before: test.before, c: test.after, req: changeRequest{}}, test.plan)
		if p.Effect != test.want.Effect || p.Replaced != test.want.Replaced || p.Added != test.want.Added || p.Removed != test.want.Removed {
			t.Errorf("%s: %s, %d replaced, %d added, %d removed", test.name, p.Effect, p.Replaced, p.Added, p.Removed)
		}
	}
}
