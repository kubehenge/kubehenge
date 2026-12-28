package mcp

import (
	"strings"
	"testing"
)

func TestAnUpgradeCheckWithoutBlockersSaysWhatToCall(t *testing.T) {
	t.Parallel()
	for checks, hinted := range map[string]bool{
		`{"webhooks":[{"name":"order-policy"}]}`: true,
		`{"blockers":["The cluster is paused"]}`: false,
	} {
		f := newFake()
		f.answers = map[string]string{"GET /api/clusters/a/demo/upgrade-checks?version=v1.2.3": checks}
		got := callTool(t, f, "check_upgrade", map[string]any{"namespace": "a", "cluster": "demo", "version": "v1.2.3"})
		if got.IsError || strings.Contains(got.text, "call upgrade_cluster") != hinted {
			t.Errorf("%s: %s", checks, got.text)
		}
	}
}

func TestFleetHealthNamesTheNodeOfAFailingPod(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"GET /api/fleet/health": `[{"name":"demo","failingPods":1,` +
		`"failing":[{"severity":"error","pod":{"namespace":"billing","name":"web-1","node":"demo-md-0-abc"}}]}]`}
	got := callTool(t, f, "check_cluster_health", map[string]any{})
	if got.IsError || !strings.Contains(got.text, "demo-md-0-abc") {
		t.Errorf("%s", got.text)
	}
}
