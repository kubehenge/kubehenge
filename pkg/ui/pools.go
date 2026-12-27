package ui

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// poolNamed is the pool a name given in a change stands for: a pool of that name, or the default
// pool for its label in any case, so that "workers" works where the interface shows "Workers".
func poolNamed(c *clusterv1.Cluster, given string) string {
	pools := provisioner.TopologyPools(c)
	if !slices.Contains(pools, given) && strings.EqualFold(given, provisioner.DefaultPoolLabel) &&
		slices.Contains(pools, workerPool) && provisioner.PoolLabel(workerPool, pools) == provisioner.DefaultPoolLabel {
		return workerPool
	}
	return given
}

// poolsNamed is a change's pools by the names of the pools they stand for. It adds each name given
// to the names spelt, by the pool it stands for.
func poolsNamed[V any](c *clusterv1.Cluster, given map[string]V, spelt map[string][]string) map[string]V {
	if given == nil {
		return nil
	}
	out := make(map[string]V, len(given))
	for name, v := range given {
		pool := poolNamed(c, name)
		if !slices.Contains(spelt[pool], name) {
			spelt[pool] = append(spelt[pool], name)
		}
		out[pool] = v
	}
	return out
}

// namePools turns every pool a change names into the pool's own name, or says what is wrong. A
// change that names one pool in two ways is refused, since which of its values was meant cannot be
// told.
func namePools(c *clusterv1.Cluster, req *changeRequest) string {
	if problem := addedPoolsProblem(c, req.Pools); problem != "" {
		return problem
	}
	spelt := map[string][]string{}
	req.WorkerPools = poolsNamed(c, req.WorkerPools, spelt)
	req.Autoscaling = poolsNamed(c, req.Autoscaling, spelt)
	req.Pools = poolsNamed(c, req.Pools, spelt)
	for _, pool := range slices.Sorted(maps.Keys(spelt)) {
		if names := spelt[pool]; len(names) > 1 {
			// The pool's own name first, then the others as given.
			slices.SortFunc(names, func(a, b string) int {
				switch {
				case a == pool:
					return -1
				case b == pool:
					return 1
				}
				return strings.Compare(a, b)
			})
			return "the change names pool " + pool + " as both " + strings.Join(names, " and ") + ". Name it once"
		}
	}
	return ""
}

// addedPoolsProblem says what is wrong with the pools a change adds, or returns "". A pool added
// takes a name of its own: not an existing pool's, and not the default pool's label, which would
// otherwise change the default pool.
func addedPoolsProblem(c *clusterv1.Cluster, pools map[string]*poolChange) string {
	existing := provisioner.TopologyPools(c)
	for _, name := range slices.Sorted(maps.Keys(pools)) {
		switch change := pools[name]; {
		case change == nil || !change.Add:
			continue
		case slices.Contains(existing, name):
			return "the cluster has a pool named " + name
		case poolNamed(c, name) != name:
			return name + " is the default pool's name"
		}
	}
	return ""
}

// poolChange adds a worker pool or changes one: its workers, and its size, which JSON null sets
// back to the cluster's workerMachine. A pool the cluster lacks is added, and needs its workers.
type poolChange struct {
	// Add says the change means to add the pool, so that a name standing for an existing pool is
	// refused rather than changing that pool.
	Add      bool            `json:"add,omitempty"`
	Replicas *int32          `json:"replicas"`
	Machine  json.RawMessage `json:"machine"`
	// Timeouts sets the pool's waits for a removed machine's node. It replaces all three, and a
	// timeout it leaves out is the class's.
	Timeouts *provisioner.NodeTimeouts `json:"timeouts"`
	// Nodes is the pool's own labels and taints, which JSON null sets back to the cluster's
	// workerNodes.
	Nodes json.RawMessage `json:"nodes"`
}

// applyPools adds, changes and removes worker pools as a change asks, by name, a null removing one.
// It says what is wrong with the change, or returns "". The API server checks the names and sizes
// as it checks a cluster applied with kubectl.
func applyPools(c *clusterv1.Cluster, pools map[string]*poolChange) string {
	workers := &c.Spec.Topology.Workers
	for _, name := range slices.Sorted(maps.Keys(pools)) {
		change := pools[name]
		i := slices.IndexFunc(workers.MachineDeployments, func(md clusterv1.MachineDeploymentTopology) bool { return md.Name == name })
		switch {
		case change == nil && i < 0:
			return noPool(c, name)
		case change == nil:
			workers.MachineDeployments = slices.Delete(workers.MachineDeployments, i, i+1)
			continue
		case i < 0:
			if problem := provisioner.PoolNameProblem(c.Name, provisioner.NodeNamePrefix(c), name); problem != "" {
				return problem
			}
			if change.Replicas == nil {
				return "Set the workers of the new pool " + name + "."
			}
			workers.MachineDeployments = append(workers.MachineDeployments, clusterv1.MachineDeploymentTopology{Class: workerClass, Name: name})
			i = len(workers.MachineDeployments) - 1
		}
		if problem := applyPool(&workers.MachineDeployments[i], change, provisioner.TopologyPools(c)); problem != "" {
			return problem
		}
	}
	return ""
}

// applyPool sets what a change gives one existing pool, or says what is wrong with it, naming the
// pool as people know it among pools.
func applyPool(md *clusterv1.MachineDeploymentTopology, change *poolChange, pools []string) string {
	if n := change.Replicas; n != nil {
		if !provisioner.ValidWorkers(*n) {
			return provisioner.WorkersRule + " in each pool"
		}
		if autoscalingOf(md.Metadata.Annotations) != nil {
			return "pool " + provisioner.PoolLabel(md.Name, pools) + " is autoscaled. Switch autoscaling off to set its workers"
		}
		md.Replicas = n
	}
	if change.Machine != nil {
		setPoolOverride(md, workerMachineVariable, change.Machine)
	}
	if t := change.Timeouts; t != nil {
		if problem := t.Problem(); problem != "" {
			return problem
		}
		t.SetOnPool(&md.Deletion)
	}
	if change.Nodes != nil {
		setPoolOverride(md, workerNodesVariable, change.Nodes)
	}
	return ""
}

// poolOverride is the index of a pool's own value of a variable, or -1 when it takes the cluster's.
func poolOverride(md *clusterv1.MachineDeploymentTopology, name string) int {
	return slices.IndexFunc(md.Variables.Overrides, func(v clusterv1.ClusterVariable) bool { return v.Name == name })
}

// setPoolOverride sets a pool's own value of a variable, or with JSON null drops it.
func setPoolOverride(md *clusterv1.MachineDeploymentTopology, name string, value json.RawMessage) {
	overrides := &md.Variables.Overrides
	i := poolOverride(md, name)
	switch {
	case string(value) == "null" && i >= 0:
		*overrides = slices.Delete(*overrides, i, i+1)
	case string(value) == "null":
	case i >= 0:
		(*overrides)[i].Value = apiextensionsv1.JSON{Raw: value}
	default:
		*overrides = append(*overrides, clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: value}})
	}
}

// poolsEffect is what a change of pools does to the machines: a new size, or new labels or taints,
// replace the pool's workers. Adding or removing a pool, or setting its workers, only adds or
// removes some.
func poolsEffect(before *clusterv1.Cluster, pools map[string]*poolChange) string {
	if timeoutsOnly(pools) {
		return effectNone
	}
	for name, change := range pools {
		if change == nil {
			continue
		}
		i := slices.IndexFunc(before.Spec.Topology.Workers.MachineDeployments, func(md clusterv1.MachineDeploymentTopology) bool { return md.Name == name })
		if i < 0 {
			continue
		}
		md := &before.Spec.Topology.Workers.MachineDeployments[i]
		if poolOverrideChanged(md, workerMachineVariable, change.Machine) || poolOverrideChanged(md, workerNodesVariable, change.Nodes) {
			return effectWorkers
		}
	}
	return effectScales
}

// poolOverrideChanged tells whether a change sets a pool's own value of a variable to something
// other than it has. A change that leaves the variable out (nil) keeps it.
func poolOverrideChanged(md *clusterv1.MachineDeploymentTopology, name string, value json.RawMessage) bool {
	if value == nil {
		return false
	}
	was := json.RawMessage("null")
	if j := poolOverride(md, name); j >= 0 {
		was = md.Variables.Overrides[j].Value.Raw
	}
	return !sameJSON(was, value)
}

// noPool refuses a pool the cluster does not have, and names those it has.
func noPool(c *clusterv1.Cluster, name string) string {
	mds := c.Spec.Topology.Workers.MachineDeployments
	names := make([]string, 0, len(mds))
	for i := range mds {
		names = append(names, mds[i].Name)
	}
	return "the cluster has no worker pool " + name + ". Its pools: " + strings.Join(names, ", ")
}
