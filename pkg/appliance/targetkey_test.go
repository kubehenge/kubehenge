package appliance

import (
	"context"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// The copy of a target's key follows a newer one, and outlives the management cluster's API.
func TestEtcdBackupsFollowTheTargetsKey(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	a, _ := backupAppliance(t, store)
	a.OpenStore = func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) { return store, nil }
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return now }
	ctx := context.Background()
	id, at, read := "first", now, error(nil)
	a.TargetKey = func(context.Context, string) (StoredTargetKey, error) {
		return StoredTargetKey{ID: id, Secret: "secret", At: at}, read
	}
	settings := EtcdBackupSettings{Target: "minio", EveryHours: 6, Keep: 2, By: "root@pam", Since: now}
	if err := a.ConfigureEtcdBackups(ctx, &settings, "", "", passphrase, false); err != nil {
		t.Fatal(err)
	}
	follow := func(want string) {
		t.Helper()
		if err := a.RefreshTargetKey(ctx); err != nil && read == nil {
			t.Fatal(err)
		}
		keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
		if err != nil || keys.AccessKeyID != want || !keys.FollowsTarget {
			t.Errorf("copy = %+v (%v), want %s", keys, err, want)
		}
	}
	follow("first")
	id, at = "newer", now.Add(time.Hour)
	follow("newer")
	id, at = "older", now
	follow("newer")
	read = context.DeadlineExceeded
	follow("newer")
	if followsTarget, lastKey := a.EtcdBackupKey(ctx); !followsTarget || !lastKey {
		t.Errorf("with the API down: follows %v, last key %v", followsTarget, lastKey)
	}
	if err := a.ConfigureEtcdBackups(ctx, &settings, "", "", passphrase, false); err != nil {
		t.Errorf("a change with the API down: %v", err)
	}
}
