package ui

import (
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestRunningVersionComesFromTheMachinesNotTheChangeRecord(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{}
	c.Spec.Topology.Version = "v1.37.1"
	c.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{Versions: []clusterv1.StatusVersion{{Version: "v1.37.1"}}}
	c.Status.Workers = &clusterv1.WorkersStatus{Versions: []clusterv1.StatusVersion{{Version: "v1.36.4"}, {Version: "v1.37.1"}}}
	if got := runningVersion(c); got != "v1.36.4" {
		t.Errorf("running = %q, want v1.36.4", got)
	}
	c.Status.Workers.Versions = []clusterv1.StatusVersion{{Version: "v1.37.1"}}
	if got := runningVersion(c); got != "" {
		t.Errorf("running after the upgrade = %q, want none", got)
	}
}
