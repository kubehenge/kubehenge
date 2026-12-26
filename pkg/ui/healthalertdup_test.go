package ui

import "testing"

func TestAlertAboutAListedPodGoesWithTheWorkloads(t *testing.T) {
	t.Parallel()
	for summary, want := range map[string]string{
		"Pod billing/invoice-worker-x7 is crash looping.": sectionPods,
		"Pod billing/other is crash looping.":             sectionAlerts,
	} {
		wl := &workloadRead{alerts: []alertmanagerAlert{{
			Labels:      map[string]string{"alertname": "KubePodCrashLooping", "severity": "warning"},
			Annotations: map[string]string{"summary": summary},
		}}}
		a := attention{{Section: sectionPods, What: "Pod invoice-worker-x7: CrashLoopBackOff", Pod: &podRef{Namespace: "billing", Name: "invoice-worker-x7"}}}
		alertsSection(wl, &a)
		if len(a) != 2 || a[1].What != "Pod crash looping" || a[1].Section != want {
			t.Errorf("%s: needing attention %+v, want the alert in %s", summary, a, want)
		}
	}
}
