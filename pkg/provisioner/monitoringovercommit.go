package provisioner

import (
	"fmt"
	"strings"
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
    kube_node_spec_taint{job="kube-state-metrics",key="node-role.kubernetes.io/control-plane",effect=~"NoSchedule|NoExecute"}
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
// the ordinary pods and there is nothing to fail over to.
func overcommitValues(values map[string]any) {
	values["defaultRules"] = map[string]any{"disabled": map[string]any{overcommitCPU: true, overcommitMemory: true}}
	values["additionalPrometheusRulesMap"] = map[string]any{overcommitRules: map[string]any{"groups": []any{map[string]any{
		"name": overcommitRules,
		"rules": []any{
			overcommitRule(overcommitCPU, "cpu", `CPU resource requests for Pods by {{ printf "%.2f" $value }} CPU shares`,
				"Cluster has overcommitted CPU resource requests."),
			overcommitRule(overcommitMemory, "memory", "memory resource requests for Pods by {{ $value | humanize }} bytes", //nolint:misspell // Prometheus' own function name
				"Cluster has overcommitted memory resource requests."),
		},
	}}}}
}
