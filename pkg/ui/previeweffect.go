package ui

import (
	"slices"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// machineEffect says what a planned change does to the cluster's machines as a whole, and to how
// many. A number that cannot be told, as of an autoscaled pool, is left at zero.
func (p *preview) machineEffect(ch *changed, plan []plannedChange) {
	before, after := ch.before.Spec.Topology, ch.c.Spec.Topology
	controlPlane := slices.ContainsFunc(plan, func(c plannedChange) bool { return c.Effect == effectControlPlane || c.Effect == effectAll })
	var workers, unsure bool
	var replaced int
	count := func(was, is *int32, hit bool) {
		if was == nil || is == nil {
			unsure = unsure || hit
			return
		}
		if hit {
			replaced += int(min(*was, *is))
		}
		p.Added += int(max(*is-*was, 0))
		p.Removed += int(max(*was-*is, 0))
	}
	count(before.ControlPlane.Replicas, after.ControlPlane.Replicas, controlPlane)
	none := int32(0)
	pools := map[string][2]*int32{}
	for i := range before.Workers.MachineDeployments {
		md := &before.Workers.MachineDeployments[i]
		pools[md.Name] = [2]*int32{md.Replicas, &none}
	}
	for i := range after.Workers.MachineDeployments {
		md := &after.Workers.MachineDeployments[i]
		was := &none
		if pair, ok := pools[md.Name]; ok {
			was = pair[0]
		}
		pools[md.Name] = [2]*int32{was, md.Replicas}
	}
	for name, pair := range pools {
		hit := poolReplaced(ch, plan, name)
		workers = workers || hit
		count(pair[0], pair[1], hit)
	}
	// Each role of a node customisation rolls only its own machines.
	unsure = unsure || slices.ContainsFunc(plan, func(c plannedChange) bool { return c.Setting == provisioner.NodeCustomisationVariable })
	switch {
	case controlPlane && workers:
		p.Effect = effectAll
	case controlPlane:
		p.Effect = effectControlPlane
	case workers:
		p.Effect = effectWorkers
	case slices.ContainsFunc(plan, func(c plannedChange) bool { return c.Effect == effectScales }):
		p.Effect = effectScales
	default:
		p.Effect = effectNone
	}
	if !unsure {
		p.Replaced = replaced
	}
}

// poolReplaced tells whether a planned change replaces the workers of the pool the cluster has.
func poolReplaced(ch *changed, plan []plannedChange, pool string) bool {
	mds := ch.before.Spec.Topology.Workers.MachineDeployments
	i := slices.IndexFunc(mds, func(md clusterv1.MachineDeploymentTopology) bool { return md.Name == pool })
	if i < 0 {
		return false
	}
	return slices.ContainsFunc(plan, func(c plannedChange) bool {
		switch {
		case c.Effect != effectWorkers && c.Effect != effectAll:
			return false
		case c.Setting == settingPools:
			change := ch.req.Pools[pool]
			return change != nil && (poolOverrideChanged(&mds[i], workerMachineVariable, change.Machine) ||
				poolOverrideChanged(&mds[i], workerNodesVariable, change.Nodes))
		default:
			return poolOverride(&mds[i], c.Setting) < 0
		}
	})
}
