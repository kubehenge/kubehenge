package ui

import "testing"

func TestAlertAboutAListedPodIsFoldedIntoItsRow(t *testing.T) {
	t.Parallel()
	for summary, want := range map[string]struct {
		rows    int
		message string
	}{
		"Pod billing/invoice-worker-x7 is crash looping.": {1, "back-off 5m0s, alert: Pod crash looping."},
		"Pod billing/other is crash looping.":             {2, "back-off 5m0s"},
	} {
		wl := &workloadRead{alerts: []alertmanagerAlert{{
			Labels:      map[string]string{"alertname": "KubePodCrashLooping", "severity": "warning"},
			Annotations: map[string]string{"summary": summary},
		}}}
		a := attention{{Severity: severityWarning, Section: sectionPods, What: "Pod invoice-worker-x7: CrashLoopBackOff", Message: "back-off 5m0s", Pod: &podRef{Namespace: "billing", Name: "invoice-worker-x7"}}}
		alertsSection(wl, &a)
		if len(a) != want.rows || a[0].Message != want.message {
			t.Errorf("%s: needing attention %+v, want %d rows and %q", summary, a, want.rows, want.message)
		}
	}
}
