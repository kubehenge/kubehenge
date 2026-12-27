package provisioner

import (
	"context"
	"slices"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// validateNodeOSTemplatesAndFits runs the checks of the node OS, its VM templates and the machines' fit.
func (v *ClusterValidator) validateNodeOSTemplatesAndFits(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	errs := v.validateNodeOS(ctx, reads, old, c)
	errs = append(errs, validateTemplates(old, c, class)...)
	return append(errs, v.validateFits(ctx, reads, old, c, class)...)
}

// validateFits refuses a new cluster that could never run on the nodes and storage Proxmox VE has,
// as the interface does: see Fit.MemoryRefusal and Fit.DiskRefusal. Where a read of Proxmox VE
// fails, or a figure is not known, nothing is refused.
func (v *ClusterValidator) validateFits(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old != nil || v.Hooks.Nodes == nil {
		return nil
	}
	fit, err := FitOf(c, class)
	if err != nil {
		// The checks of the sizes and the placement refuse what is wrong with them.
		return nil
	}
	online, sites, err := reads.allowedOnline(ctx, c)
	if err != nil {
		_ = reads.admit(ctx, err)
		return nil
	}
	wanted, _, _ := optionalVariable[[]string](c, allowedNodesVariable)
	if len(wanted) == 0 && sites != nil {
		wanted = sites.Nodes
	}
	// A node that is away may be the one with room. NodesLackMemory waits for the memory.
	if slices.ContainsFunc(wanted, func(name string) bool {
		return !slices.ContainsFunc(online, func(n Node) bool { return n.Name == name })
	}) {
		return nil
	}
	totals := make([]int64, len(online))
	names := make([]string, len(online))
	for i := range online {
		totals[i], names[i] = online[i].TotalBytes, online[i].Name
	}
	msg := fit.MemoryRefusal(totals)
	if msg == "" && sites != nil {
		msg = fit.DiskRefusal(sites.Space, names)
	}
	if msg == "" {
		return nil
	}
	return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology"), msg)}
}
