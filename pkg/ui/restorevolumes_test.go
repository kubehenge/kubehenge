package ui

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestARestoreWithALongNameKeepsItsVolumes(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("a", 60) + "-20261012020000"
	restore := velero("Restore", name, nil, map[string]any{"spec": map[string]any{"backupName": "b"}})
	restore.SetUID("uid-1")
	// Velero cuts the name label at 63 characters and adds the UID label.
	cut := velero("PodVolumeRestore", "cut", map[string]string{"velero.io/restore-name": name[:63], "velero.io/restore-uid": "uid-1"}, map[string]any{})
	other := velero("PodVolumeRestore", "other", map[string]string{"velero.io/restore-name": name[:63], "velero.io/restore-uid": "uid-2"}, map[string]any{})
	if got := restoreOf(restore, []unstructured.Unstructured{*cut, *other}).Volumes; got != 1 {
		t.Errorf("%d volumes, want 1", got)
	}
}
