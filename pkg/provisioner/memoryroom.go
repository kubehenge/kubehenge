package provisioner

import (
	"context"
	"fmt"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const mibPerGiB = 1024

// addedMemoryMiB is the memory the machines a change may add need: control planes beyond those the
// cluster had, and each pool's workers beyond its most before, at their size. Machines a resize
// replaces are not counted. A cluster that is new adds nothing here: the creation hook places it.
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

// memoryShort warns of a change that adds machines needing more memory than the Proxmox VE nodes
// the cluster may use have free together. It warns rather than refuses, since free memory is no
// limit: Proxmox VE counts ballooned guests and a ZFS cache as used, and memory frees and fills as
// other VMs come and go. Where a node does not report its memory, or Proxmox VE does not answer,
// there is nothing to judge by.
func (h *Hooks) memoryShort(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) admission.Warnings {
	if h.Nodes == nil || class == nil || old == nil || !machinesChanged(old, c) {
		return nil
	}
	added, err := addedMemoryMiB(old, c, class)
	if err != nil || added <= 0 {
		// A size that does not read is refused by the checks of the sizes.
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
	return admission.Warnings{fmt.Sprintf("The machines this adds need %.1f GiB of memory and the Proxmox VE nodes have %.1f GiB free. They start only once there is room",
		float64(added)/mibPerGiB, float64(free)/mibPerGiB)}
}
