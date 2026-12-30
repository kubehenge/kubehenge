package provisioner

import (
	"fmt"
	"regexp"
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const MaxClusterName = 40

const MaxPoolNames = MaxClusterName + len("md-0")

const MaxWorkers = MaxAutoscaledWorkers

var VersionFormats = map[templates.Distribution]*regexp.Regexp{
	templates.Kubeadm: regexp.MustCompile(`^v1\.\d+\.\d+$`),
	templates.RKE2:    regexp.MustCompile(`^v1\.\d+\.\d+\+rke2r\d+$`),
	templates.K3s:     regexp.MustCompile(`^v1\.\d+\.\d+\+k3s\d+$`),
	templates.Talos:   regexp.MustCompile(`^v1\.\d+\.\d+$`),
}

func VersionExample(d templates.Distribution) string {
	switch d {
	case templates.RKE2:
		return "v1.36.5+rke2r1"
	case templates.K3s:
		return "v1.36.5+k3s1"
	case templates.Kubeadm, templates.Talos:
	}
	return "v1.36.5"
}

var (
	ClusterNameRule  = fmt.Sprintf("up to %d lowercase letters, digits and dashes, starting with a letter, not ending with a dash", MaxClusterName)
	ControlPlaneRule = "control planes: 1, 3, 5 or 7"
	WorkersRule      = fmt.Sprintf("workers: 0 to %d", MaxWorkers)
	PoolNameRule     = "Pool names take lowercase letters, digits and dashes, and start with a letter."
	PoolReservedRule = "Pool name control-plane is taken."
	PoolLengthRule   = fmt.Sprintf("A pool's and its cluster's names take %d characters at most together.", MaxPoolNames)
	NamePrefixRule   = fmt.Sprintf("node name prefix: up to %d lowercase letters, digits and dashes, starting with a letter, not ending with a dash", MaxClusterName)
	PrefixPoolRule   = fmt.Sprintf("A pool's name and the node name prefix take %d characters at most together.", MaxPoolNames)
)

const NodeNamePrefixVariable = "nodeNamePrefix"

func NodeNamePrefix(c *clusterv1.Cluster) string {
	p, _, err := optionalVariable[string](c, NodeNamePrefixVariable)
	if err != nil {
		return ""
	}
	return p
}

func PoolNameProblem(cluster, prefix, pool string) string {
	switch {
	case len(validation.IsDNS1035Label(pool)) != 0:
		return PoolNameRule
	case pool == "control-plane":
		return PoolReservedRule
	case len(cluster)+len(pool) > MaxPoolNames:
		return PoolLengthRule
	case prefix != "" && len(prefix)+len(pool) > MaxPoolNames:
		return PrefixPoolRule
	}
	return ""
}

func ValidClusterName(name string) bool {
	return len(validation.IsDNS1035Label(name)) == 0 && len(name) <= MaxClusterName
}

func ValidControlPlane(n int32) bool { return n >= 1 && n <= 7 && n%2 == 1 }

func ValidWorkers(n int32) bool { return n >= 0 && n <= MaxWorkers }

func VersionRule(d templates.Distribution, version string) string {
	if f := VersionFormats[d]; f != nil && !f.MatchString(version) {
		return "Kubernetes version: use the form " + VersionExample(d)
	}
	return ""
}

func UpgradeRule(from, to string) string {
	was, ok := parseKubeVersion(from)
	if !ok {
		return ""
	}
	now, ok := parseKubeVersion(to)
	if !ok {
		return ""
	}
	if now.less(was) {
		return fmt.Sprintf("Kubernetes version: from %s, go up one minor version at most, never down. Kubernetes cannot go back, restore a backup to return to the older version", from)
	}
	if now.Minor > was.Minor+1 {
		return fmt.Sprintf("Kubernetes version: from %s, go up one minor version at most, never down", from)
	}
	return ""
}

func SkipsMinor(from, to string) bool {
	was, okWas := parseKubeVersion(from)
	now, okNow := parseKubeVersion(to)
	return okWas && okNow && now.Minor > was.Minor+1
}

func NextMinor(current string, versions []string) string {
	cur, ok := parseKubeVersion(current)
	if !ok {
		return ""
	}
	var next kubeVersion
	for _, raw := range versions {
		if v, ok := parseKubeVersion(raw); ok && v.Minor == cur.Minor+1 && (next.Raw == "" || next.less(v)) {
			next = v
		}
	}
	return next.Raw
}

func machineVersions(c *clusterv1.Cluster) ([]string, []string) {
	var controlPlane []string
	if cp := c.Status.ControlPlane; cp != nil {
		for _, v := range cp.Versions {
			controlPlane = append(controlPlane, v.Version)
		}
	}
	all := slices.Clone(controlPlane)
	if w := c.Status.Workers; w != nil {
		for _, v := range w.Versions {
			all = append(all, v.Version)
		}
	}
	return controlPlane, all
}

func lowestVersion(versions []string) string {
	lowest, found := kubeVersion{}, ""
	for _, v := range versions {
		p, ok := parseKubeVersion(v)
		if !ok {
			return ""
		}
		if found == "" || p.less(lowest) {
			lowest, found = p, v
		}
	}
	return found
}

func RunningVersion(c *clusterv1.Cluster) string {
	_, all := machineVersions(c)
	return lowestVersion(all)
}

func VersionMoveRule(c *clusterv1.Cluster, version string) string {
	spec := c.Spec.Topology.Version
	if version == spec {
		return ""
	}
	cpVersions, _ := machineVersions(c)
	if UpgradeRunning(c) {
		if UpgradeStuck(c) && (UpgradeRule(spec, version) == "" || version == lowestVersion(cpVersions)) {
			return ""
		}
		return UpgradeRunningRule
	}
	if msg := UpgradeRule(spec, version); msg != "" {
		return msg
	}
	if cp := lowestVersion(cpVersions); cp != "" && UpgradeRule(cp, version) != "" {
		return fmt.Sprintf("Kubernetes version: the control plane still runs %s, wait until it reaches %s before the next step", cp, spec)
	}
	return ""
}

func UpgradeStuck(c *clusterv1.Cluster) bool {
	return UpgradeRunning(c) && (meta.IsStatusConditionTrue(c.Status.Conditions, MachinesStalledCondition) ||
		meta.IsStatusConditionTrue(c.Status.Conditions, UpgradeHeldCondition))
}

func UpgradeRunning(c *clusterv1.Cluster) bool {
	cond := meta.FindStatusCondition(c.Status.Conditions, clusterv1.ClusterTopologyReconciledCondition)
	return cond != nil && cond.Reason == clusterv1.ClusterTopologyReconciledClusterUpgradingReason
}

const UpgradeRunningRule = "Kubernetes version: an upgrade is running, wait until it is done"

func validateTopology(old, c *clusterv1.Cluster) field.ErrorList {
	var errs field.ErrorList
	topology := field.NewPath("spec", "topology")
	if old == nil && !ValidClusterName(c.Name) {
		errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), c.Name, ClusterNameRule))
	}
	if msg := versionChangeRule(old, c); msg != "" {
		errs = append(errs, field.Invalid(topology.Child("version"), c.Spec.Topology.Version, msg))
	}
	if n := c.Spec.Topology.ControlPlane.Replicas; n != nil && !ValidControlPlane(*n) {
		errs = append(errs, field.Invalid(topology.Child("controlPlane", "replicas"), *n, ControlPlaneRule))
	}
	errs = append(errs, NodeTimeoutsOf(&c.Spec.Topology.ControlPlane.Deletion).errors(topology.Child("controlPlane", "deletion"))...)
	errs = append(errs, validateNamePrefix(old, c, topology.Child("variables").Key(NodeNamePrefixVariable))...)
	return append(errs, validatePools(old, c, topology.Child("workers", "machineDeployments"))...)
}

func versionChangeRule(old, c *clusterv1.Cluster) string {
	if old != nil && old.Spec.Topology.Version == c.Spec.Topology.Version {
		return ""
	}
	if msg := VersionRule(distributionOf(c), c.Spec.Topology.Version); msg != "" || old == nil {
		return msg
	}
	return VersionMoveRule(old, c.Spec.Topology.Version)
}

func validateNamePrefix(old, c *clusterv1.Cluster, path *field.Path) field.ErrorList {
	p := NodeNamePrefix(c)
	if p == "" || (old != nil && NodeNamePrefix(old) == p) {
		return nil
	}
	if !ValidClusterName(p) {
		return field.ErrorList{field.Invalid(path, p, NamePrefixRule)}
	}
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		if pool := c.Spec.Topology.Workers.MachineDeployments[i].Name; len(p)+len(pool) > MaxPoolNames {
			return field.ErrorList{field.Invalid(path, p, PrefixPoolRule)}
		}
	}
	return nil
}

func validatePools(old, c *clusterv1.Cluster, pools *field.Path) field.ErrorList {
	var errs field.ErrorList
	named, had := map[string]bool{}, map[string]bool{}
	if old != nil {
		for i := range old.Spec.Topology.Workers.MachineDeployments {
			had[old.Spec.Topology.Workers.MachineDeployments[i].Name] = true
		}
	}
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		md := &c.Spec.Topology.Workers.MachineDeployments[i]
		if n := md.Replicas; n != nil && !ValidWorkers(*n) {
			errs = append(errs, field.Invalid(pools.Index(i).Child("replicas"), *n, WorkersRule+" in each pool"))
		}
		errs = append(errs, NodeTimeoutsOfPool(&md.Deletion).errors(pools.Index(i).Child("deletion"))...)
		problem := ""
		if !had[md.Name] {
			problem = PoolNameProblem(c.Name, NodeNamePrefix(c), md.Name)
		}
		switch {
		case problem != "":
			errs = append(errs, field.Invalid(pools.Index(i).Child("name"), md.Name, problem))
		case named[md.Name]:
			errs = append(errs, field.Duplicate(pools.Index(i).Child("name"), md.Name))
		}
		named[md.Name] = true
	}
	return errs
}
