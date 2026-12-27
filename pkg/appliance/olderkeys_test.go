package appliance

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func olderKey(t *testing.T) *age.X25519Identity {
	t.Helper()
	x, err := age.GenerateX25519Identity() //nolint:staticcheck // the keys 0.6 made are the ones under test
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestAnOlderReleasesKeyStillTakesBackups(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	a, vol, bucket := volumeAppliance(t, &now)
	configure(t, a, now)
	x := olderKey(t)
	sealed, err := sealIdentity(x, passphrase, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = vol.Put(t.Context(), provisioner.ManagementEtcdIdentity(""), bytes.NewReader(sealed), nil); err != nil {
		t.Fatal(err)
	}
	for key := range bucket.objects {
		if strings.HasSuffix(key, "identity.age") {
			bucket.objects[key] = sealed
		}
	}
	talos, err := a.Credential(t.Context(), passphrase, "talosconfig")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.setUpVolumeBackups(t.Context(), talos, nil, passphrase); err != nil {
		t.Fatal(err)
	}
	configure(t, a, now)
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if err != nil || keys.Recipient != x.Recipient().String() {
		t.Fatalf("the older key is not the one in use: %v, %v", keys, err)
	}
	if _, err = a.TakeEtcdSnapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := a.EtcdBackups(); st.Error != "" || st.Volume == nil || st.Volume.Error != "" || st.Volume.Last == nil {
		t.Fatalf("the backups with an older key: %+v, volume %+v", st, st.Volume)
	}
}

func TestAPostQuantumRecipientReplacesAnOlderRecoveryKey(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	x := olderKey(t)
	if err := WriteFileAtomic(a.specKeyFile(), []byte(x.String())); err != nil {
		t.Fatal(err)
	}
	storeSpecs(t, a, "one", "two")
	requireOpensOnlyWith(t, store, x)
	extra, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	s := EtcdBackupSettings{
		Target: "minio", EveryHours: 6, Keep: 3, By: "root@pam", Since: *at,
		SpecRecipients: []string{extra.Recipient().String()},
	}
	if err = a.ConfigureEtcdBackups(t.Context(), &s, "AKID", "secret", passphrase, false); err != nil {
		t.Fatal(err)
	}
	requireOpensOnlyWith(t, store, specKeyOf(t, a), x)
	requireOpensOnlyWith(t, store, extra, x)
	if a.EtcdBackups().SpecKeyPending {
		t.Fatal("the older key is kept")
	}
}
