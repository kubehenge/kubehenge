package provisioner

import (
	"fmt"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const RancherMinimumCores = 4

func checkRancherNodes(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	r, err := rancherOf(cluster)
	if err != nil || !r.Install {
		return err
	}
	topology := cluster.Spec.Topology
	var small []string
	cores, _, err := nodeSize(cluster, class, "controlPlaneMachine", topology.ControlPlane.Variables.Overrides)
	if err != nil {
		return err
	}
	if cores < RancherMinimumCores {
		small = append(small, fmt.Sprintf("control planes have %d", cores))
	}
	for i := range topology.Workers.MachineDeployments {
		md := &topology.Workers.MachineDeployments[i]
		if workerRange(md).most == 0 {
			continue
		}
		cores, _, err := nodeSize(cluster, class, "workerMachine", md.Variables.Overrides)
		if err != nil {
			return err
		}
		if cores < RancherMinimumCores {
			small = append(small, fmt.Sprintf("pool %s has %d", PoolLabel(md.Name, TopologyPools(cluster)), cores))
		}
	}
	if len(small) > 0 {
		return fmt.Errorf("every node needs at least %d vCPUs for Rancher: %s",
			RancherMinimumCores, strings.Join(small, ", "))
	}
	return nil
}
