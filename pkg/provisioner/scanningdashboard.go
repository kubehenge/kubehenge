package provisioner

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
)

// vulnerabilityDashboard shows what the scanners found, by cluster where other clusters send their metrics.
func vulnerabilityDashboard() *corev1.ConfigMap {
	const counts = `trivy_image_vulnerabilities{severity=~"Critical|High",cluster=~"$cluster"}`
	panel := func(id, x, y, width int, kind, title, expr, legend string) map[string]any {
		return map[string]any{
			"id": id, "type": kind, "title": title,
			"gridPos": map[string]any{"x": x, "y": y, "w": width, "h": 9},
			"targets": []any{map[string]any{"expr": expr, "legendFormat": legend, "instant": kind != "timeseries"}},
		}
	}
	dashboard, err := json.Marshal(map[string]any{
		"title": "Vulnerabilities with a fix", "uid": "kubehenge-vulnerabilities", "schemaVersion": 39,
		"time": map[string]any{"from": "now-30d", "to": "now"},
		"templating": map[string]any{"list": []any{map[string]any{
			"name": "cluster", "type": "query", "query": "label_values(trivy_image_vulnerabilities, cluster)",
			"includeAll": true, "allValue": ".*", "refresh": 2,
		}}},
		"panels": []any{
			panel(1, 0, 0, 12, "bargauge", "By severity", "sum by (severity) ("+counts+")", "{{severity}}"),
			panel(2, 12, 0, 12, "bargauge", "By namespace", "sum by (cluster, namespace) ("+counts+")", "{{cluster}} {{namespace}}"),
			panel(3, 0, 9, 24, "timeseries", "Over time", "sum by (severity) ("+counts+")", "{{severity}}"),
		},
	})
	if err != nil {
		panic(err)
	}
	return &corev1.ConfigMap{
		APIVersion: "v1", Kind: "ConfigMap", Name: "kubehenge-vulnerabilities", Namespace: MonitoringNamespace,
		Labels: map[string]string{"grafana_dashboard": "1"},
		Data:   map[string]string{"kubehenge-vulnerabilities.json": string(dashboard)},
	}
}
