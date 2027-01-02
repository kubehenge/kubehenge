package tfprovider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/client"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const workerClass = "worker"

type cluster struct {
	client.Cluster

	WorkerPools []serverPool               `json:"workerPools"`
	Variables   map[string]json.RawMessage `json:"variables"`
}

type serverPool struct {
	Name        string                   `json:"name"`
	Replicas    int32                    `json:"replicas"`
	Autoscaling *autoscalingModel        `json:"autoscaling"`
	Machine     map[string]any           `json:"machine"`
	Nodes       nodeSettings             `json:"nodes"`
	Timeouts    provisioner.NodeTimeouts `json:"timeouts"`
}

type nodeSettings struct {
	Labels []nodeLabel `json:"labels,omitempty"`
	Taints []nodeTaint `json:"taints,omitempty"`
}

type nodeLabel struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type nodeTaint struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

func poolsOf(ctx context.Context, m types.Map) (map[string]poolModel, diag.Diagnostics) {
	pools := map[string]poolModel{}
	if m.IsNull() || m.IsUnknown() {
		return pools, nil
	}
	diags := m.ElementsAs(ctx, &pools, false)
	return pools, diags
}

func int32Of(v types.Int64) *int32 {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	n := int32(v.ValueInt64()) //nolint:gosec // the server refuses what is out of range
	return &n
}

func numberOf(n *int32) types.Int64 {
	if n == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*n))
}

func machineNumbers(p *poolModel) map[string]*types.Int64 {
	return map[string]*types.Int64{"cores": &p.Cores, "memoryMiB": &p.MemoryMiB, "diskGiB": &p.DiskGiB}
}

func labelList(labels map[string]string) []nodeLabel {
	out := make([]nodeLabel, 0, len(labels))
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		out = append(out, nodeLabel{Key: key, Value: labels[key]})
	}
	return out
}

func taintList(taints []taintModel) []nodeTaint {
	out := make([]nodeTaint, 0, len(taints))
	for _, t := range taints {
		out = append(out, nodeTaint{Key: t.Key, Value: t.Value.ValueString(), Effect: t.Effect})
	}
	return out
}

func sorted(n nodeSettings) nodeSettings {
	n.Labels = slices.Clone(n.Labels)
	slices.SortFunc(n.Labels, func(a, b nodeLabel) int { return cmp.Compare(a.Key, b.Key) })
	return n
}

func timeoutsOf(m *nodeTimeoutModel) provisioner.NodeTimeouts {
	if m == nil {
		return provisioner.NodeTimeouts{}
	}
	return provisioner.NodeTimeouts{Drain: int32Of(m.Drain), VolumeDetach: int32Of(m.VolumeDetach), Deletion: int32Of(m.Deletion)}
}

func workerRange(pools map[string]poolModel) (fewest, most int32) { //nolint:nonamedreturns // two counts of one type
	for _, p := range pools {
		if a := p.Autoscaling; a != nil {
			fewest, most = fewest+a.Min, most+a.Max
		} else if n := int32Of(p.Replicas); n != nil {
			fewest, most = fewest+*n, most+*n
		}
	}
	return fewest, most
}

func encoded(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding the settings: %w", err)
	}
	return raw, nil
}

func same(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

func manifestOf(ctx context.Context, m *model) (string, error) {
	pools, diags := poolsOf(ctx, m.Pools)
	if diags.HasError() {
		return "", fmt.Errorf("reading the pools: %s", diags.Errors()[0].Detail())
	}
	c := &clusterv1.Cluster{}
	c.APIVersion, c.Kind = clusterv1.GroupVersion.String(), "Cluster"
	c.Name, c.Namespace = m.Name.ValueString(), m.Namespace.ValueString()
	c.Spec.Topology.ClassRef.Name = "kubehenge-" + m.Distribution.ValueString()
	c.Spec.Topology.Version = m.Version.ValueString()
	c.Spec.Topology.ControlPlane.Replicas = int32Of(m.ControlPlaneReplicas)
	for _, name := range slices.Sorted(maps.Keys(pools)) {
		p := pools[name]
		md, err := deploymentOf(name, &p)
		if err != nil {
			return "", err
		}
		c.Spec.Topology.Workers.MachineDeployments = append(c.Spec.Topology.Workers.MachineDeployments, md)
	}
	variables, err := variablesOf(m.Variables)
	if err != nil {
		return "", err
	}
	if c.Spec.Topology.Variables, err = variableList(variables); err != nil {
		return "", err
	}
	raw, err := encoded(c)
	return string(raw), err
}

func deploymentOf(name string, p *poolModel) (clusterv1.MachineDeploymentTopology, error) {
	md := clusterv1.MachineDeploymentTopology{Class: workerClass, Name: name, Replicas: int32Of(p.Replicas)}
	if a := p.Autoscaling; a != nil {
		md.Metadata.Annotations = map[string]string{
			provisioner.AutoscalerMinAnnotation: strconv.Itoa(int(a.Min)),
			provisioner.AutoscalerMaxAnnotation: strconv.Itoa(int(a.Max)),
		}
	}
	overrides := map[string]any{}
	machine := map[string]any{}
	for key, v := range machineNumbers(p) {
		if n := int32Of(*v); n != nil {
			machine[key] = *n
		}
	}
	if len(machine) > 0 {
		overrides["workerMachine"] = machine
	}
	if p.Labels != nil || p.Taints != nil {
		overrides["workerNodes"] = nodeSettings{Labels: labelList(p.Labels), Taints: taintList(p.Taints)}
	}
	timeoutsOf(p.Timeouts).SetOnPool(&md.Deletion)
	var err error
	md.Variables.Overrides, err = variableList(overrides)
	return md, err
}

func variableList(values map[string]any) ([]clusterv1.ClusterVariable, error) {
	var out []clusterv1.ClusterVariable
	for _, name := range slices.Sorted(maps.Keys(values)) {
		value, err := encoded(values[name])
		if err != nil {
			return nil, err
		}
		v := clusterv1.ClusterVariable{Name: name}
		v.Value.Raw = value
		out = append(out, v)
	}
	return out, nil
}
