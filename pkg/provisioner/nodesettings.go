package provisioner

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const WorkerNodesVariable = "workerNodes"

type NodeSettings struct {
	Labels []NodeLabel `json:"labels,omitempty"`
	Taints []NodeTaint `json:"taints,omitempty"`
}

type NodeLabel struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

type NodeTaint struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

func PoolNodeSettings(cluster *clusterv1.Cluster, overrides []clusterv1.ClusterVariable) (NodeSettings, error) {
	var out NodeSettings
	for _, vars := range [][]clusterv1.ClusterVariable{overrides, cluster.Spec.Topology.Variables} {
		v := variableNamed(vars, WorkerNodesVariable)
		if v == nil {
			continue
		}
		if err := json.Unmarshal(v.Value.Raw, &out); err != nil {
			return NodeSettings{}, fmt.Errorf("variable %s: %w", WorkerNodesVariable, err)
		}
		break
	}
	return out, nil
}

func (n NodeSettings) LabelList() string {
	parts := make([]string, 0, len(n.Labels))
	for _, l := range n.Labels {
		parts = append(parts, l.Key+"="+l.Value)
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (n NodeSettings) TaintList() string {
	parts := make([]string, 0, len(n.Taints))
	for _, t := range n.Taints {
		parts = append(parts, t.Key+"="+t.Value+":"+t.Effect)
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (n NodeSettings) CoreTaints() []corev1.Taint {
	out := make([]corev1.Taint, 0, len(n.Taints))
	for _, t := range n.Taints {
		out = append(out, corev1.Taint{Key: t.Key, Value: t.Value, Effect: corev1.TaintEffect(t.Effect)})
	}
	return out
}
