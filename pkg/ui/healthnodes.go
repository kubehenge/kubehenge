package ui

import (
	"slices"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const clockSkewLimit = 30 * time.Second

func leaseSkews(leases []coordinationv1.Lease) map[string]time.Duration {
	out := make(map[string]time.Duration, len(leases))
	for i := range leases {
		var written time.Time
		for _, f := range leases[i].ManagedFields {
			if f.Time != nil && f.Time.After(written) {
				written = f.Time.Time
			}
		}
		if t := leases[i].Spec.RenewTime; t != nil && !written.IsZero() {
			out[leases[i].Name] = t.Sub(written)
		}
	}
	return out
}

func clockSkewAttention(a *attention, v *nodeView, skew time.Duration) {
	if !v.Ready || skew.Abs() <= clockSkewLimit {
		return
	}
	direction := "ahead of"
	if skew < 0 {
		direction = "behind"
	}
	a.addMachine(v.Machine, severityWarning, roleWord(v.Role)+" "+v.Name+" clock is off by "+skew.Abs().Round(time.Second).String(),
		"The node's clock is "+direction+" the cluster's API server's. Tokens and certificates fail on a clock this far out. Check the time daemon on the node and the Proxmox VE host's time.", time.Time{})
}

func ignoredTaint(t corev1.Taint) bool {
	return t.Key == controlPlaneTaint || strings.HasPrefix(t.Key, "node.kubernetes.io/") || strings.HasPrefix(t.Key, "node.cilium.io/") ||
		strings.HasPrefix(t.Key, "node.cloudprovider.kubernetes.io/") || strings.HasPrefix(t.Key, "node.cluster.x-k8s.io/") ||
		t.Key == "ToBeDeletedByClusterAutoscaler" || t.Key == "DeletionCandidateOfClusterAutoscaler"
}

func taintDriftAttention(a *attention, c *clusterv1.Cluster, v *nodeView, n *corev1.Node) {
	if v.Role != workerRole || v.Pool == "" {
		return
	}
	var overrides []clusterv1.ClusterVariable
	if i := slices.IndexFunc(c.Spec.Topology.Workers.MachineDeployments, func(md clusterv1.MachineDeploymentTopology) bool { return md.Name == v.Pool }); i >= 0 {
		overrides = c.Spec.Topology.Workers.MachineDeployments[i].Variables.Overrides
	}
	want, err := provisioner.PoolNodeSettings(c, overrides)
	if err != nil {
		return
	}
	wanted := want.CoreTaints()
	var extra, missing []string
	for _, t := range n.Spec.Taints {
		if !ignoredTaint(t) && !slices.ContainsFunc(wanted, func(w corev1.Taint) bool { return w.MatchTaint(&t) }) {
			extra = append(extra, taintText(t))
		}
	}
	for _, w := range wanted {
		if !slices.ContainsFunc(n.Spec.Taints, func(t corev1.Taint) bool { return w.MatchTaint(&t) }) {
			missing = append(missing, taintText(w))
		}
	}
	v.Taints = extra
	if len(extra) == 0 && len(missing) == 0 {
		return
	}
	var parts []string
	if len(extra) > 0 {
		parts = append(parts, "Not in the pool's taints: "+strings.Join(extra, ", ")+". A node replacement removes them. Add them to the pool's labels and taints to keep them.")
	}
	if len(missing) > 0 {
		parts = append(parts, "Missing from the node: "+strings.Join(missing, ", ")+".")
	}
	a.addMachine(v.Machine, severityWarning, roleWord(v.Role)+" "+v.Name+": taints differ from pool "+provisioner.PoolLabel(v.Pool, provisioner.TopologyPools(c)), strings.Join(parts, " "), time.Time{})
}

func taintText(t corev1.Taint) string {
	if t.Value == "" {
		return t.Key + ":" + string(t.Effect)
	}
	return t.Key + "=" + t.Value + ":" + string(t.Effect)
}
