package provisioner

import (
	"context"
	"strings"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// memoryNodes reports nodes with the free memory given, in MiB.
type memoryNodes []int64

func (m memoryNodes) OnlineNodes(context.Context) ([]Node, error) {
	out := make([]Node, len(m))
	for i, free := range m {
		out[i] = Node{Name: "pve" + string(rune('1'+i)), CPULevel: 3, FreeMiB: free, MemoryKnown: true}
	}
	return out, nil
}

func poolsOf(replicas ...int32) []clusterv1.MachineDeploymentTopology {
	out := make([]clusterv1.MachineDeploymentTopology, 0, len(replicas))
	for i, n := range replicas {
		out = append(out, clusterv1.MachineDeploymentTopology{Name: []string{"md-0", "gpu"}[i], Replicas: &n})
	}
	return out
}

func TestAdmissionWarnsOfMachinesBeyondTheFreeMemory(t *testing.T) {
	t.Parallel()
	old := storedCluster("team-a", "web", "ceph")
	old.Spec.Topology.Workers.MachineDeployments = poolsOf(1)
	for name, tc := range map[string]struct {
		free []int64
		pool []int32
		want string
	}{
		// The class's machines are 4096 MiB.
		"a new pool that fits":        {[]int64{8192}, []int32{1, 1}, ""},
		"a new pool beyond the room":  {[]int64{4096}, []int32{1, 2}, "These machines need 8.0 GiB and the Proxmox VE nodes have 4.0 GiB free"},
		"free memory adds up":         {[]int64{4096, 4096}, []int32{1, 2}, ""},
		"workers removed":             {[]int64{0}, []int32{0}, ""},
		"workers moved, none added":   {[]int64{0}, []int32{1}, ""},
		"more workers than there fit": {[]int64{4096}, []int32{3}, "These machines need 8.0 GiB"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := hooksFor(t, old.DeepCopy())
			h.Nodes = memoryNodes(tc.free)
			c := old.DeepCopy()
			c.Spec.Topology.Workers.MachineDeployments = poolsOf(tc.pool...)
			warnings, err := (&ClusterValidator{Hooks: h}).ValidateUpdate(t.Context(), old, c)
			if err != nil && strings.Contains(err.Error(), "memory") {
				t.Fatalf("refused for memory, which only warns: %v", err)
			}
			got := strings.Join(warnings, "\n")
			switch {
			case tc.want == "" && strings.Contains(got, "of memory"):
				t.Errorf("warned: %s", got)
			case tc.want != "" && !strings.Contains(got, tc.want):
				t.Errorf("want %q, got %q", tc.want, got)
			}
		})
	}
}

func TestAPoolCannotBeNamedControlPlane(t *testing.T) {
	t.Parallel()
	if got := PoolNameProblem("web", "", "control-plane"); got != PoolReservedRule {
		t.Errorf("control-plane: %q", got)
	}
	if got := PoolNameProblem("web", "", "gpu"); got != "" {
		t.Errorf("gpu: %q", got)
	}
	if got := PoolNameProblem("web", strings.Repeat("a", MaxClusterName), "pool-1"); got != PrefixPoolRule {
		t.Errorf("a long prefix: %q", got)
	}
}
