package provisioner

import (
	"regexp"
	"slices"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

type MachineReach struct {
	ControlPlane, Workers bool
}

var templateName = regexp.MustCompile(`(?:^|[\s({|$=,])\.([A-Za-z_][A-Za-z0-9_]*)`)

func VariableReach(class *clusterv1.ClusterClass) map[string]MachineReach {
	out := map[string]MachineReach{}
	for i := range class.Spec.Patches {
		reach, found := patchReach(&class.Spec.Patches[i])
		for _, n := range found {
			was := out[n]
			out[n] = MachineReach{ControlPlane: was.ControlPlane || reach.ControlPlane, Workers: was.Workers || reach.Workers}
		}
	}
	delete(out, "builtin")
	return out
}

func patchReach(p *clusterv1.ClusterClassPatch) (MachineReach, []string) {
	var reach MachineReach
	found := patchVariables(p.EnabledIf)
	for _, d := range p.Definitions {
		m := d.Selector.MatchResources
		reach.ControlPlane = reach.ControlPlane || m.ControlPlane != nil && *m.ControlPlane
		reach.Workers = reach.Workers || m.MachineDeploymentClass != nil || m.MachinePoolClass != nil
		for _, jp := range d.JSONPatches {
			if jp.ValueFrom == nil {
				continue
			}
			if v := jp.ValueFrom.Variable; v != "" {
				root, _, _ := strings.Cut(v, ".")
				found = append(found, root)
			}
			found = append(found, patchVariables(jp.ValueFrom.Template)...)
		}
	}
	return reach, found
}

func patchVariables(template string) []string {
	found := templateName.FindAllStringSubmatch(template, -1)
	out := make([]string, 0, len(found))
	for _, m := range found {
		out = append(out, m[1])
	}
	return out
}

const SingleControlPlaneRoll = "Replaces the only control plane. The API stops if the old or new node fails mid-roll."

const NoWorkersLeft = "Removes every worker. Pods stay pending until one is added."

const CISSwitchedOff = "CIS hardening off: every machine in the cluster is rebuilt and the cluster gets weaker."

func SwitchesCISOff(old, c *clusterv1.Cluster) bool {
	if old == nil {
		return false
	}
	was, _, _ := optionalVariable[bool](old, cisVariable)
	is, _, err := optionalVariable[bool](c, cisVariable)
	return was && !is && err == nil
}

func RemovesEveryWorker(old, c *clusterv1.Cluster) bool {
	most := func(cl *clusterv1.Cluster) int32 {
		var total int32
		for i := range cl.Spec.Topology.Workers.MachineDeployments {
			total += workerRange(&cl.Spec.Topology.Workers.MachineDeployments[i]).most
		}
		return total
	}
	return old != nil && most(old) > 0 && most(c) == 0
}

func rollsOnlyControlPlane(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) bool {
	if old == nil {
		return false
	}
	if r := c.Spec.Topology.ControlPlane.Replicas; r == nil || *r != 1 {
		return false
	}
	if old.Spec.Topology.Version != c.Spec.Topology.Version {
		return true
	}
	reach := VariableReach(class)
	return slices.ContainsFunc(c.Spec.Topology.Variables, func(v clusterv1.ClusterVariable) bool {
		return reach[v.Name].ControlPlane && variableChanged(old, c, v.Name)
	}) || slices.ContainsFunc(old.Spec.Topology.Variables, func(v clusterv1.ClusterVariable) bool {
		return reach[v.Name].ControlPlane && variableChanged(old, c, v.Name)
	})
}
