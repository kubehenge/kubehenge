package ui

import "testing"

// The alert carries the labels and annotations of the monitoring chart's KubePodCrashLooping rule.
func crashAlert(namespace, pod string) alertmanagerAlert {
	return alertmanagerAlert{
		Labels: map[string]string{"alertname": "KubePodCrashLooping", "severity": "warning", "namespace": namespace, "pod": pod, "container": "app"},
		Annotations: map[string]string{
			"summary":     "Pod is crash looping.",
			"description": "Pod " + namespace + "/" + pod + ` (app) is in waiting state (reason: "CrashLoopBackOff") on cluster .`,
		},
	}
}

func TestAlertAboutAListedPodIsFoldedIntoItsRow(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		alert   alertmanagerAlert
		rows    int
		message string
	}{
		"its own pod":                        {crashAlert("billing", "web-1"), 1, "back-off 5m0s, alert: Pod crash looping."},
		"a pod whose name starts with its":   {crashAlert("billing", "web-10"), 2, "back-off 5m0s"},
		"the same name in another namespace": {crashAlert("shop", "web-1"), 2, "back-off 5m0s"},
		"no pod label": {alertmanagerAlert{
			Labels:      map[string]string{"alertname": "KubeQuotaExceeded", "severity": "warning", "namespace": "billing"},
			Annotations: map[string]string{"summary": "billing/web-1 is over quota."},
		}, 2, "back-off 5m0s"},
	} {
		wl := &workloadRead{alerts: []alertmanagerAlert{test.alert}}
		a := attention{{Severity: severityWarning, Section: sectionPods, What: "Pod web-1: CrashLoopBackOff", Message: "back-off 5m0s", Pod: &podRef{Namespace: "billing", Name: "web-1"}}}
		alertsSection(wl, &a)
		if len(a) != test.rows || a[0].Message != test.message {
			t.Errorf("%s: needing attention %+v, want %d rows and %q", name, a, test.rows, test.message)
		}
	}
}
