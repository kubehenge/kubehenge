package provisioner

import (
	"encoding/json"
	"fmt"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const ControlPlaneSizesAnnotation = "kubehenge.dev/control-plane-sizes"

type controlPlaneSize struct {
	Workers   int32 `json:"workers"`
	Cores     int   `json:"cores"`
	MemoryMiB int   `json:"memoryMiB"`
}

func (s controlPlaneSize) covers(need controlPlaneSize) bool {
	return s.Cores >= need.Cores && s.MemoryMiB >= need.MemoryMiB
}

type machineSize struct {
	Cores     *int `json:"cores,omitempty"`
	MemoryMiB *int `json:"memoryMiB,omitempty"`
	DiskGiB   *int `json:"diskGiB,omitempty"`
}

func checkControlPlaneSize(old, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	need, have, err := controlPlaneFit(cluster, class)
	if err != nil || have.covers(need) {
		return err
	}
	if old != nil {
		oldNeed, oldHave, err := controlPlaneFit(old, class)
		if err == nil && !oldHave.covers(oldNeed) && oldNeed.covers(need) && have.covers(oldHave) {
			return nil
		}
	}
	if have.Workers == 0 {
		return fmt.Errorf("without workers, control planes need %d vCPUs and %d MiB each, not %d vCPUs and %d MiB",
			need.Cores, need.MemoryMiB, have.Cores, have.MemoryMiB)
	}
	return fmt.Errorf("with %d workers, control planes need %d vCPUs and %d MiB each, not %d vCPUs and %d MiB",
		have.Workers, need.Cores, need.MemoryMiB, have.Cores, have.MemoryMiB)
}

func controlPlaneFit(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) (controlPlaneSize, controlPlaneSize, error) {
	var need, have controlPlaneSize
	topology := cluster.Spec.Topology
	for i := range topology.Workers.MachineDeployments {
		have.Workers += workerRange(&topology.Workers.MachineDeployments[i]).most
	}
	guide, ok := class.Annotations[ControlPlaneSizesAnnotation]
	if !ok {
		return need, have, nil
	}
	var sizes []controlPlaneSize
	if err := json.Unmarshal([]byte(guide), &sizes); err != nil {
		return need, have, fmt.Errorf("class %s, annotation %s: %w", class.Name, ControlPlaneSizesAnnotation, err)
	}
	for _, s := range sizes {
		if s.Workers <= have.Workers {
			need = s
		}
	}
	if have.Workers == 0 {
		worker := classMinimumSize(class, "workerMachine")
		need.Cores += worker.Cores
		need.MemoryMiB += worker.MemoryMiB
	}
	var err error
	have.Cores, have.MemoryMiB, err = nodeSize(cluster, class, "controlPlaneMachine", topology.ControlPlane.Variables.Overrides)
	return need, have, err
}

func nodeSize(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass, name string, overrides []clusterv1.ClusterVariable) (int, int, error) {
	set, err := nodeShape(cluster, class, name, overrides)
	if err != nil {
		return 0, 0, err
	}
	return *set.Cores, *set.MemoryMiB, nil
}

func nodeShape(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass, name string, overrides []clusterv1.ClusterVariable) (machineSize, error) {
	var set machineSize
	for _, vars := range [][]clusterv1.ClusterVariable{overrides, cluster.Spec.Topology.Variables} {
		v := variableNamed(vars, name)
		if v == nil {
			continue
		}
		if err := json.Unmarshal(v.Value.Raw, &set); err != nil {
			return set, fmt.Errorf("variable %s: %w", name, err)
		}
		break
	}
	if set.Cores == nil || set.MemoryMiB == nil || set.DiskGiB == nil {
		defaults, err := classDefaultSize(class, name)
		if err != nil {
			return set, err
		}
		if set.Cores == nil {
			set.Cores = defaults.Cores
		}
		if set.MemoryMiB == nil {
			set.MemoryMiB = defaults.MemoryMiB
		}
		if set.DiskGiB == nil {
			set.DiskGiB = defaults.DiskGiB
		}
	}
	if set.Cores == nil || set.MemoryMiB == nil {
		return set, fmt.Errorf("class %s gives %s no default vCPUs or memory", class.Name, name)
	}
	return set, nil
}

func variableNamed(vars []clusterv1.ClusterVariable, name string) *clusterv1.ClusterVariable {
	for i := range vars {
		if vars[i].Name == name {
			return &vars[i]
		}
	}
	return nil
}

func classMinimumSize(class *clusterv1.ClusterClass, name string) controlPlaneSize {
	var size controlPlaneSize
	for i := range class.Spec.Variables {
		v := &class.Spec.Variables[i]
		if v.Name != name {
			continue
		}
		for field, value := range map[string]*int{"cores": &size.Cores, "memoryMiB": &size.MemoryMiB} {
			if m := v.Schema.OpenAPIV3Schema.Properties[field].Minimum; m != nil {
				*value = int(*m)
			}
		}
	}
	return size
}

func classDefaultSize(class *clusterv1.ClusterClass, name string) (machineSize, error) {
	var size machineSize
	for i := range class.Spec.Variables {
		v := &class.Spec.Variables[i]
		if v.Name != name {
			continue
		}
		schema := v.Schema.OpenAPIV3Schema
		if schema.Default != nil {
			if err := json.Unmarshal(schema.Default.Raw, &size); err != nil {
				return size, fmt.Errorf("class %s, variable %s: default: %w", class.Name, name, err)
			}
		}
		for field, value := range map[string]**int{"cores": &size.Cores, "memoryMiB": &size.MemoryMiB, "diskGiB": &size.DiskGiB} {
			d := schema.Properties[field].Default
			if d == nil {
				continue
			}
			var n int
			if err := json.Unmarshal(d.Raw, &n); err != nil {
				return size, fmt.Errorf("class %s, variable %s: default %s: %w", class.Name, name, field, err)
			}
			*value = &n
		}
	}
	return size, nil
}
