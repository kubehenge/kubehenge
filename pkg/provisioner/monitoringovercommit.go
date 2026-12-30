package provisioner

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	overcommitRules  = "kubehenge-overcommit"
	overcommitCPU    = "KubeCPUOvercommit"
	overcommitMemory = "KubeMemoryOvercommit"
)

// overcommitExpr fires where requests exceed the whole cluster, or what stays without its largest
// node where at least two nodes take ordinary pods.
func overcommitExpr(resource string) string {
	requests := fmt.Sprintf("sum by (cluster) (namespace_%s:kube_pod_container_resource_requests:sum{})", resource)
	allocatable := fmt.Sprintf(`kube_node_status_allocatable{job="kube-state-metrics",resource=%q}`, resource)
	return fmt.Sprintf(`(
  %[1]s - (sum by (cluster) (%[2]s) - max by (cluster) (%[2]s)) > 0
  and
  count by (cluster) (
    max by (cluster, node) (%[2]s)
    unless on (cluster, node)
    kube_node_spec_taint{job="kube-state-metrics",key!~"node\\.kubernetes\\.io/.+",effect=~"NoSchedule|NoExecute"}
  ) >= 2
)
or
%[1]s - sum by (cluster) (%[2]s) > 0`, requests, allocatable)
}

func overcommitRule(alert, resource, amount, summary string) map[string]any {
	return map[string]any{
		"alert": alert,
		"expr":  overcommitExpr(resource),
		"for":   "10m",
		"labels": map[string]any{
			"severity": "warning",
		},
		annotationsKey: map[string]any{
			"description": "Cluster {{ $labels.cluster }} has overcommitted " + amount + " and cannot tolerate node failure.",
			"runbook_url": "https://runbooks.prometheus-operator.dev/runbooks/kubernetes/" + strings.ToLower(alert),
			"summary":     summary,
		},
	}
}

// overcommitValues replace the chart's two overcommit alerts, which also warn where one node takes
// the ordinary pods and there is nothing to fail over to. What the chart's own values switch off
// stays off.
func overcommitValues(values, chart map[string]any) {
	values["defaultRules"] = map[string]any{"disabled": map[string]any{overcommitCPU: true, overcommitMemory: true}}
	if !defaultRule(chart, true, "create") || !defaultRule(chart, true, "rules", "kubernetesResources") {
		return
	}
	var rules []any
	if !defaultRule(chart, false, "disabled", overcommitCPU) {
		rules = append(rules, overcommitRule(overcommitCPU, "cpu", `CPU resource requests for Pods by {{ printf "%.2f" $value }} CPU shares`,
			"Cluster has overcommitted CPU resource requests."))
	}
	if !defaultRule(chart, false, "disabled", overcommitMemory) {
		rules = append(rules, overcommitRule(overcommitMemory, "memory", "memory resource requests for Pods by {{ $value | humanize }} bytes", //nolint:misspell // Prometheus' own function name
			"Cluster has overcommitted memory resource requests."))
	}
	if len(rules) > 0 {
		values["additionalPrometheusRulesMap"] = map[string]any{overcommitRules: map[string]any{"groups": []any{map[string]any{"name": overcommitRules, "rules": rules}}}}
	}
}

// defaultRule is a switch under the chart values' defaultRules, or unset where they leave it.
func defaultRule(chart map[string]any, unset bool, path ...string) bool {
	on, found, err := unstructured.NestedBool(chart, append([]string{"defaultRules"}, path...)...)
	if err != nil || !found {
		return unset
	}
	return on
}
