package ui

import (
	"strings"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// A failed Talos upgrade is a warning on the Health page, so the verdict and notifications show it,
// and it names the node, the reason and both ways out.
func TestHealthSaysATalosUpgradeFailed(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{Name: "web"}
	c.Annotations = map[string]string{provisioner.TalosUpgradeFailedAnnotation: "web-cp-1 to v1.14.4 at 2026-12-09T10:00:00Z: the node is not Ready 15m0s after it rebooted"}
	var a attention
	watchAttention(c, &a)
	if len(a) != 1 || a[0].Severity != severityWarning || a[0].What != "Talos upgrade failed" || a[0].Since.IsZero() {
		t.Fatalf("%+v", a)
	}
	for _, want := range []string{"web-cp-1", "v1.14.4", "not Ready 15m0s after it rebooted", "Try again", "kubehenge.dev/talos-upgrade-failed"} {
		if !strings.Contains(a[0].Message, want) {
			t.Errorf("%q misses %q", a[0].Message, want)
		}
	}
	if v := verdict(c, false, a.sorted()); v != verdictDegraded {
		t.Errorf("verdict %q", v)
	}
}
