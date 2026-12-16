package provisioner

import (
	"fmt"
	"slices"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// Fit is what a cluster's machines ask of Proxmox VE: the memory of the largest machine, the disks
// of the machines it starts with (each autoscaled pool at its minimum), and the nodes and storage it
// chose.
type Fit struct {
	LargestMiB int64
	DiskGiB    int64
	// Pools are the control planes, then each worker pool, with the disk of one machine.
	Pools   []PoolFit
	Nodes   []string
	Storage string
}

// PoolFit is one pool's share of a Fit. Name is empty for the control planes. Machines are those the
// pool runs without the autoscaler: its replicas, or the autoscaler's minimum. Most is what the
// autoscaler may grow it to.
type PoolFit struct {
	Name     string
	Machines int64
	Most     int64
	DiskGiB  int64
}

// FitOf reads what a cluster's machines ask for, with the class's sizes where the cluster sets none.
func FitOf(c *clusterv1.Cluster, class *clusterv1.ClusterClass) (Fit, error) {
	var f Fit
	largest, err := largestMachineMiB(c, class)
	if err != nil {
		return f, err
	}
	f.LargestMiB = largest
	topology := &c.Spec.Topology
	controlPlanes := int64(1)
	if topology.ControlPlane.Replicas != nil {
		controlPlanes = int64(*topology.ControlPlane.Replicas)
	}
	shape, err := nodeShape(c, class, "controlPlaneMachine", topology.ControlPlane.Variables.Overrides)
	if err != nil {
		return f, err
	}
	f.Pools = append(f.Pools, PoolFit{Machines: controlPlanes, Most: controlPlanes, DiskGiB: diskOf(shape)})
	for i := range topology.Workers.MachineDeployments {
		md := &topology.Workers.MachineDeployments[i]
		shape, err = nodeShape(c, class, "workerMachine", md.Variables.Overrides)
		if err != nil {
			return f, err
		}
		bounds := workerRange(md)
		f.Pools = append(f.Pools, PoolFit{Name: md.Name, Machines: int64(bounds.least), Most: int64(bounds.most), DiskGiB: diskOf(shape)})
	}
	for _, p := range f.Pools {
		f.DiskGiB += p.Machines * p.DiskGiB
	}
	f.Nodes, f.Storage, err = placementVariables(c)
	if err != nil {
		return f, fmt.Errorf("reading the cluster's nodes and storage: %w", err)
	}
	return f, nil
}

// MemoryRefusal says why no node could run the cluster's largest machine, or "" when one could.
// totals are the memory in bytes of each online node the cluster may use, 0 where a node does not
// report it. Memory merely in use now is left to the controller, whose NodesLackMemory condition has
// the cluster wait for room, and so is an autoscaled pool's maximum.
func (f *Fit) MemoryRefusal(totals []int64) string {
	if len(totals) == 0 || slices.ContainsFunc(totals, func(total int64) bool { return total == 0 || total >= f.LargestMiB*bytesPerMiB }) {
		return ""
	}
	return fmt.Sprintf("machines: no node this cluster may use has %s of memory for its largest machine. Lower the machine's memory", NeededGiB(f.LargestMiB))
}

// DiskRefusal says why the disks the cluster starts with exceed the free space of its storage on
// the nodes it may use, or "" when they fit or the storage does not reserve a disk's whole size.
func (f *Fit) DiskRefusal(storages []pve.Storage, nodes []string) string {
	if f.Storage == "" {
		return ""
	}
	free, thick := pve.FreeOn(storages, f.Storage, nodes)
	if need := f.DiskGiB * bytesPerGiB; !thick || free < 0 || need <= free {
		return ""
	}
	return fmt.Sprintf("machines: the disks need %d GiB and storage %s has %d GiB free. Lower a disk size or the node count",
		f.DiskGiB, f.Storage, free/bytesPerGiB)
}

func diskOf(m machineSize) int64 {
	if m.DiskGiB == nil {
		return 0
	}
	return int64(*m.DiskGiB)
}
