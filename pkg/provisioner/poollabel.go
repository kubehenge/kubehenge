package provisioner

import (
	"slices"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const DefaultPool = "md-0"

const DefaultPoolLabel = "Workers"

func PoolLabel(name string, pools []string) string {
	if name == DefaultPool && !slices.Contains(pools, strings.ToLower(DefaultPoolLabel)) {
		return DefaultPoolLabel
	}
	return name
}

func TopologyPools(c *clusterv1.Cluster) []string {
	names := make([]string, len(c.Spec.Topology.Workers.MachineDeployments))
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		names[i] = c.Spec.Topology.Workers.MachineDeployments[i].Name
	}
	return names
}
