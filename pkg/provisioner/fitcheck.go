package provisioner

import (
	"context"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func (v *ClusterValidator) validateNodeOSTemplatesAndFits(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	errs := v.validateNodeOS(ctx, reads, old, c)
	errs = append(errs, validateTemplates(old, c, class)...)
	return append(errs, v.validateFits(ctx, reads, old, c, class)...)
}

func (v *ClusterValidator) validateFits(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old != nil || v.Hooks.Nodes == nil {
		return nil
	}
	fit, err := FitOf(c, class)
	if err != nil {
		return nil
	}
	online, sites, err := reads.allowedOnline(ctx, c)
	if err != nil {
		_ = admitOnReadFailure(ctx, err)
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
