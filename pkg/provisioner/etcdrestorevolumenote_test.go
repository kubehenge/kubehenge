package provisioner

import (
	"strings"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// A restore that changed the cluster says what it leaves alone.
func TestEtcdRestoreSaysVolumesAreNotRestored(t *testing.T) {
	t.Parallel()
	run := &restoreRun{cluster: &clusterv1.Cluster{}}
	run.status.Snapshot, run.status.Machine = "snap", "web-cp-a"
	if m := run.succeededMessage(); !strings.Contains(m, "Volume data is not restored, and disks and volumes made after the snapshot stay as they are.") {
		t.Errorf("message %q", m)
	}
}
