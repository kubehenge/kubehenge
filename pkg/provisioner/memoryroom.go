package provisioner

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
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

// checkMemoryRoom refuses a change that adds machines needing more memory than the Proxmox VE nodes
// the cluster may use have free together. Where a node does not report its memory there is nothing
// to judge by.
func (h *Hooks) checkMemoryRoom(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	if h.Nodes == nil || class == nil {
		return nil
	}
	added, err := addedMemoryMiB(old, c, class)
	if err != nil || added <= 0 {
		// A size that does not read is refused by the checks of the sizes.
		return nil //nolint:nilerr // see above
	}
	online, _, err := reads.allowedOnline(ctx, c)
	if err != nil {
		return err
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
	return fmt.Errorf("memory: the machines this adds need %.1f GiB and the Proxmox VE nodes have %.1f GiB free. Add fewer machines or make them smaller",
		float64(added)/mibPerGiB, float64(free)/mibPerGiB)
}

// validateMemoryRoom holds a change of the machines to the memory the nodes have free.
func (v *ClusterValidator) validateMemoryRoom(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old == nil || !machinesChanged(old, c) {
		return nil
	}
	if err := admitOnReadFailure(ctx, v.Hooks.checkMemoryRoom(ctx, reads, old, c, class)); err != nil {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology", "workers"), err.Error())}
	}
	return nil
}
