package provisioner

import (
	"context"
	"fmt"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const mibPerGiB = 1024

func addedMemoryMiB(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) (int64, error) {
	if old == nil {
		return 0, nil
	}
	topology := &c.Spec.Topology
	var total int64
	if now, was := topology.ControlPlane.Replicas, old.Spec.Topology.ControlPlane.Replicas; now != nil && was != nil && *now > *was {
		_, memory, err := nodeSize(c, class, "controlPlaneMachine", topology.ControlPlane.Variables.Overrides)
		if err != nil {
			return 0, err
		}
		total += int64(*now-*was) * int64(memory)
	}
	before := map[string]int32{}
	for i := range old.Spec.Topology.Workers.MachineDeployments {
		md := &old.Spec.Topology.Workers.MachineDeployments[i]
		before[md.Name] = workerRange(md).most
	}
	for i := range topology.Workers.MachineDeployments {
		md := &topology.Workers.MachineDeployments[i]
		more := workerRange(md).most - before[md.Name]
		if more <= 0 {
			continue
		}
		_, memory, err := nodeSize(c, class, "workerMachine", md.Variables.Overrides)
		if err != nil {
			return 0, err
		}
		total += int64(more) * int64(memory)
	}
	return total, nil
}

// Free memory is no limit: Proxmox VE counts ballooned guests and a ZFS cache as used.
func (h *Hooks) memoryShort(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) admission.Warnings {
	if h.Nodes == nil || class == nil || old == nil || !machinesChanged(old, c) {
		return nil
	}
	added, err := addedMemoryMiB(old, c, class)
	if err != nil || added <= 0 {
		return nil
	}
	online, _, err := reads.allowedOnline(ctx, c)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "reading the Proxmox VE nodes' free memory")
		return nil
	}
	var free int64
	for _, n := range online {
		if !n.MemoryKnown {
			return nil
		}
		free += n.FreeMiB
	}
	if len(online) == 0 || added <= free {
		return nil
	}
	return admission.Warnings{fmt.Sprintf("These machines need %.1f GiB and the Proxmox VE nodes have %.1f GiB free. They start once there is room.",
		float64(added)/mibPerGiB, float64(free)/mibPerGiB)}
}
