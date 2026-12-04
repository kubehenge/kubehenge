package ui

import "testing"

// An alert about a pod that has its own row adds none, so one crashing pod is not listed twice.
func TestAlertsAddNoRowForAListedPod(t *testing.T) {
	t.Parallel()
	rows := []attentionView{{What: "Pod invoice-worker: CrashLoopBackOff", Pod: &podRef{Namespace: "billing", Name: "invoice-worker-x7"}}}
	if !namesListedPod(rows, "Pod billing/invoice-worker-x7 is crash looping.") {
		t.Error("an alert about the listed pod adds a row")
	}
	if namesListedPod(rows, "Pod billing/other is crash looping.") || namesListedPod(nil, "Pod billing/invoice-worker-x7 is crash looping.") {
		t.Error("an alert about another pod, or with no pod listed, adds no row")
	}
}
