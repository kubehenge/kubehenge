package appliance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// failingTalos refuses to make a backup talosconfig.
type failingTalos struct{ *fakeManagementTalos }

func (failingTalos) BackupConfig(context.Context, []byte, string, time.Duration) ([]byte, error) {
	return nil, errors.New("the node does not answer")
}

func TestEtcdBackupCredentialIsRenewedWithinThirtyDaysAndKeptOnFailure(t *testing.T) {
	t.Parallel()
	a, talos := backupAppliance(t, newMemoryStore())
	ctx := context.Background()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return now }
	settings := EtcdBackupSettings{Target: "minio", EveryHours: 6, Keep: 2, By: "root@pam", Since: now}
	if err := a.ConfigureEtcdBackups(ctx, &settings, "AKID", "secret", passphrase); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		raw, err := os.ReadFile(a.etcdBackupFile(talosconfigName))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	setExpiry := func(in time.Duration) string {
		t.Helper()
		old := fmt.Sprintf("context: m\ncontexts:\n  m:\n    crt: %s\n    key: a2V5\n", testCertificate(t, now.Add(in)))
		if err := os.WriteFile(a.etcdBackupFile(talosconfigName), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		return old
	}

	setExpiry(90 * 24 * time.Hour)
	if err := a.renewEtcdBackupWhenDue(ctx, now); err != nil || read() == "backup talosconfig" {
		t.Fatalf("renewed with 90 days left: %v", err)
	}

	a.Talos = failingTalos{talos}
	old := setExpiry(10 * 24 * time.Hour)
	if err := a.renewEtcdBackupWhenDue(ctx, now); err == nil || read() != old {
		t.Fatalf("a failed renewal returned %v and left %q", err, read())
	}
	if err := a.renewEtcdBackupWhenDue(ctx, now.Add(time.Hour)); err != nil {
		t.Fatalf("tried again within a day: %v", err)
	}

	a.Talos = talos
	if err := a.renewEtcdBackupWhenDue(ctx, now.Add(25*time.Hour)); err != nil || read() != "backup talosconfig" {
		t.Fatalf("next day: %v, %q", err, read())
	}
}
