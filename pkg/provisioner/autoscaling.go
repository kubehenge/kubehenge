package provisioner

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	AutoscalerMinAnnotation = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size"
	AutoscalerMaxAnnotation = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size"
	MaxAutoscaledWorkers    = 100
)

const capacityPrefix = "capacity.cluster-autoscaler.kubernetes.io/"

const capacityShare = 0.9

const mebibytesPerGibibyte = 1024

type workerBounds struct{ least, most int32 }

func poolScale(md *clusterv1.MachineDeploymentTopology) (workerBounds, bool, error) {
	minValue, hasMin := md.Metadata.Annotations[AutoscalerMinAnnotation]
	maxValue, hasMax := md.Metadata.Annotations[AutoscalerMaxAnnotation]
	if !hasMin && !hasMax {
		return workerBounds{}, false, nil
	}
	if !hasMin || !hasMax {
		return workerBounds{}, true, fmt.Errorf("set both %s and %s", AutoscalerMinAnnotation, AutoscalerMaxAnnotation)
	}
	lo, err1 := strconv.ParseInt(minValue, 10, 32)
	hi, err2 := strconv.ParseInt(maxValue, 10, 32)
	if err1 != nil || err2 != nil {
		return workerBounds{}, true, errors.New("minimum and maximum workers are whole numbers")
	}
	return workerBounds{least: int32(lo), most: int32(hi)}, true, nil
}

func workerRange(md *clusterv1.MachineDeploymentTopology) workerBounds {
	if bounds, ok, err := poolScale(md); ok && err == nil {
		return bounds
	}
	if md.Replicas != nil {
		return workerBounds{least: *md.Replicas, most: *md.Replicas}
	}
	return workerBounds{least: 1, most: 1}
}

func autoscaled(cluster *clusterv1.Cluster) bool {
	return slices.ContainsFunc(cluster.Spec.Topology.Workers.MachineDeployments, func(md clusterv1.MachineDeploymentTopology) bool {
		_, ok, _ := poolScale(&md)
		return ok
	})
}

func placedInCluster(c *clusterv1.Cluster) bool {
	settings, err := autoscalerSettingsOf(c)
	return err == nil && settings.Placement == PlacementWorkload
}

// Replicas stay unset on autoscaled pools: Cluster API would otherwise set them back on every change.
func validateAutoscaling(old, c *clusterv1.Cluster, managementAPI string) field.ErrorList {
	var errs field.ErrorList
	if managementAPI == "" && autoscaled(c) && placedInCluster(c) && (old == nil || !placedInCluster(old) || !autoscaled(old)) {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "topology", "variables").Key(AutoscalerVariable).Child("placement"),
			"the autoscaler cannot run inside the cluster: Kubehenge was installed without the management cluster's address (managementEndpoint)"))
	}
	pools := field.NewPath("spec", "topology", "workers", "machineDeployments")
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		md := &c.Spec.Topology.Workers.MachineDeployments[i]
		path := pools.Index(i)
		bounds, ok, err := poolScale(md)
		lo, hi := bounds.least, bounds.most
		switch {
		case !ok:
			continue
		case err != nil:
			errs = append(errs, field.Invalid(path.Child("metadata", "annotations"), md.Metadata.Annotations,
				"pool "+PoolLabel(md.Name, TopologyPools(c))+": "+err.Error()))
			continue
		case lo < 0 || hi < 1 || lo > hi || hi > MaxAutoscaledWorkers:
			errs = append(errs, field.Invalid(path.Child("metadata", "annotations"), fmt.Sprintf("%d to %d", lo, hi),
				fmt.Sprintf("minimum 0 or more, maximum 1 to %d and not below the minimum", MaxAutoscaledWorkers)))
		}
		if md.Replicas != nil {
			errs = append(errs, field.Forbidden(path.Child("replicas"), "leave replicas unset on an autoscaled pool"))
		}
	}
	return errs
}

func checkNodeAddresses(old, c *clusterv1.Cluster) error {
	now, ok := addressNeed(c)
	if !ok || now.short() <= 0 {
		return nil
	}
	if old != nil {
		if was, ok := addressNeed(old); ok && was.short() >= now.short() {
			return nil
		}
	}
	return fmt.Errorf("the cluster may run %d machines at once but has %d node addresses. Add addresses", now.need, now.have)
}

type addresses struct{ need, have int }

func (a addresses) short() int { return a.need - a.have }

func addressNeed(c *clusterv1.Cluster) (addresses, bool) {
	network, err := variable[nodeNetwork](c, networkVariable)
	if err != nil {
		return addresses{}, false
	}
	have := maxCount
	for _, family := range network.families() {
		f := network.of(family)
		if f == nil {
			return addresses{}, false
		}
		n, err := addressCount(f.Addrs)
		if err != nil {
			return addresses{}, false
		}
		have = min(have, n)
	}
	need := 1
	if r := c.Spec.Topology.ControlPlane.Replicas; r != nil {
		need += int(*r)
	} else {
		need++
	}
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		need += int(workerRange(&c.Spec.Topology.Workers.MachineDeployments[i]).most)
	}
	return addresses{need: need, have: have}, true
}

func addressCount(entries []string) (int, error) {
	n := 0
	for _, e := range entries {
		e = strings.TrimSpace(e)
		s, err := parseSpan(e)
		if err != nil {
			return 0, err
		}
		size := spanSize(s)
		if p, err := netip.ParsePrefix(e); err == nil && size < maxCount {
			size -= len(reservedAddresses(p))
		}
		n = min(n+size, maxCount)
	}
	return n, nil
}

// The autoscaler looks for node labels in the MachineDeployment's own, so a pool at zero needs them here.
func capacityAnnotations(size machineSize, machineLabels map[string]string, nodes NodeSettings) map[string]string {
	a := map[string]string{
		capacityPrefix + "cpu":    strconv.Itoa(*size.Cores),
		capacityPrefix + "memory": fmt.Sprintf("%dMi", int(float64(*size.MemoryMiB)*capacityShare)),
	}
	if size.DiskGiB != nil && *size.DiskGiB > 0 {
		a[capacityPrefix+"ephemeral-disk"] = fmt.Sprintf("%dMi", int(float64(*size.DiskGiB*mebibytesPerGibibyte)*capacityShare))
	}
	var labels []string
	for _, k := range slices.Sorted(maps.Keys(machineLabels)) {
		if nodeLabel(k) {
			labels = append(labels, k+"="+machineLabels[k])
		}
	}
	if own := nodes.LabelList(); own != "" {
		labels = append(labels, own)
	}
	if len(labels) > 0 {
		a[capacityPrefix+"labels"] = strings.Join(labels, ",")
	}
	if taints := nodes.TaintList(); taints != "" {
		a[capacityPrefix+"taints"] = taints
	}
	return a
}

func nodeLabel(key string) bool {
	domain, _, found := strings.Cut(key, "/")
	if !found {
		return false
	}
	for _, d := range []string{"node.cluster.x-k8s.io", "node-role.kubernetes.io", "node-restriction.kubernetes.io"} {
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	return false
}
