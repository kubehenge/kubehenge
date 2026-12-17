package provisioner

import (
	"fmt"
	"slices"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

type Fit struct {
	LargestMiB int64
	DiskGiB    int64
	Pools      []PoolFit
	Nodes      []string
	Storage    string
}

type PoolFit struct {
	Name     string
	Machines int64
	Most     int64
	DiskGiB  int64
}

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

func (f *Fit) MemoryRefusal(totals []int64) string {
	if len(totals) == 0 || slices.ContainsFunc(totals, func(total int64) bool { return total == 0 || total >= f.LargestMiB*bytesPerMiB }) {
		return ""
	}
	return fmt.Sprintf("machines: no node this cluster may use has %s of memory for its largest machine. Lower the machine's memory", NeededGiB(f.LargestMiB))
}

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
