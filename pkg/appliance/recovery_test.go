package appliance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const exportPassphrase = "an export passphrase of its own"

func backedUp(t *testing.T) (*Appliance, *memoryStore, *time.Time) {
	t.Helper()
	store := newMemoryStore()
	a, _ := backupAppliance(t, store)
	at := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return at }
	return a, store, &at
}

func configure(t *testing.T, a *Appliance, at time.Time) {
	t.Helper()
	s := EtcdBackupSettings{Target: "minio", EveryHours: 6, Keep: 3, By: "root@pam", Since: at}
	if err := a.ConfigureEtcdBackups(context.Background(), &s, "AKID", "secret", passphrase, false); err != nil {
		t.Fatal(err)
	}
}

// freshAppliance is a new appliance on the same bucket, with no management cluster of its own.
func freshAppliance(t *testing.T, store *memoryStore) (*Appliance, *fakeManagementTalos) {
	t.Helper()
	fresh, talos := backupAppliance(t, store)
	for _, name := range []string{"management/terraform.tfstate", "management/settings.json", "interface.kubeconfig"} {
		if err := os.Remove(filepath.Join(fresh.Dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return fresh, talos
}

func TestEtcdBackupWarningStandsUntilDismissedForThirtyDays(t *testing.T) {
	t.Parallel()
	a, _, now := backedUp(t)
	st := a.EtcdBackups()
	if !st.Warning.Shown() {
		t.Fatalf("backups are off, yet no warning stands: %+v", st.Warning)
	}
	if err := a.DismissEtcdBackupWarning("alice@pve"); err != nil {
		t.Fatal(err)
	}
	st = a.EtcdBackups()
	d := st.Warning.Dismissal
	if st.Warning.Shown() || d == nil || d.By != "alice@pve" || !d.At.Equal(*now) || !d.Until.Equal(now.Add(30*24*time.Hour)) {
		t.Fatalf("dismissal %+v", d)
	}
	*now = now.Add(29 * 24 * time.Hour)
	if a.EtcdBackups().Warning.Shown() {
		t.Fatal("the warning came back before the 30 days ended")
	}
	*now = now.Add(2 * 24 * time.Hour)
	if !a.EtcdBackups().Warning.Shown() {
		t.Fatal("the warning stayed silent past the 30 days")
	}
	configure(t, a, *now)
	if a.EtcdBackups().Warning != nil {
		t.Fatal("the warning stands with backups on")
	}
	if err := a.DismissEtcdBackupWarning("alice@pve"); !errors.Is(err, ErrNoWarning) {
		t.Fatalf("dismissed a warning that does not stand: %v", err)
	}
}

func TestEtcdBackupWarningIsOnlyForARunningManagementCluster(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	if a.EtcdBackups().Warning != nil {
		t.Fatal("warned before any management cluster exists")
	}
	if err := a.DismissEtcdBackupWarning("alice@pve"); !errors.Is(err, ErrNoWarning) {
		t.Fatalf("dismissed with no management cluster: %v", err)
	}
}

func TestExportIsDueUntilTakenAndAfterEachChange(t *testing.T) {
	t.Parallel()
	a, _, now := backedUp(t)
	ctx := context.Background()
	if _, err := a.ExportState(ctx, passphrase, exportPassphrase); !errors.Is(err, ErrNoEtcdBackups) {
		t.Fatalf("export without backups: %v", err)
	}
	configure(t, a, *now)
	if a.EtcdBackups().ExportDue {
		t.Fatal("an export is due before any snapshot")
	}
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if st := a.EtcdBackups(); !st.ExportDue || st.ExportedAt != nil {
		t.Fatalf("after a snapshot with no export: %+v", st)
	}
	requirePassphrase(t, a)
	if _, err := a.ExportState(ctx, "wrong passphrase, long enough", exportPassphrase); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("wrong state passphrase: %v", err)
	}
	if _, err := a.ExportState(ctx, passphrase, "short"); err == nil {
		t.Fatal("exported under a short passphrase")
	}
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"AKID", "secret", "endpoints"} {
		if bytes.Contains(bundle, []byte(secret)) {
			t.Fatalf("the export holds %q in the clear", secret)
		}
	}
	if st := a.EtcdBackups(); st.ExportDue || st.ExportedAt == nil {
		t.Fatalf("after an export: %+v", st)
	}
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	keys.SecretAccessKey = "another secret"
	if err = writeJSONFile(a.etcdBackupFile("keys.json"), keys); err != nil {
		t.Fatal(err)
	}
	if !a.EtcdBackups().ExportDue {
		t.Fatal("a changed access key leaves the export current")
	}
}

func TestExportIsDueAfterAnAppliedSettingsChange(t *testing.T) {
	t.Parallel()
	a, _, now := backedUp(t)
	ctx := context.Background()
	configure(t, a, *now)
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ExportState(ctx, passphrase, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	saved := a.SavedSettings()
	if err := writeJSONFile(filepath.Join(a.workdir(), "settings.json"), saved); err != nil {
		t.Fatal(err)
	}
	if a.EtcdBackups().ExportDue {
		t.Fatal("an apply with unchanged settings makes the export due")
	}
	saved.Nodes = append(saved.Nodes, "pve2")
	if err := writeJSONFile(filepath.Join(a.workdir(), "settings.json"), saved); err != nil {
		t.Fatal(err)
	}
	if !a.EtcdBackups().ExportDue {
		t.Fatal("a changed applied setting leaves the export current")
	}
}

func TestExportIsDueAtOnceWhenTheRecoveryKeyIsMade(t *testing.T) {
	t.Parallel()
	a, _, now := backedUp(t)
	configure(t, a, *now)
	if st := a.EtcdBackups(); st.ExportDue || st.SpecKey {
		t.Fatalf("before any Secret was sealed: %+v", st)
	}
	if _, err := a.SealSpecSecret([]byte(`{"k":"dg=="}`)); err != nil {
		t.Fatal(err)
	}
	if st := a.EtcdBackups(); !st.ExportDue || !st.SpecKey {
		t.Fatalf("the key exists, no snapshot was taken and no export was: %+v", st)
	}
	if _, err := a.ExportState(context.Background(), passphrase, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	if a.EtcdBackups().ExportDue {
		t.Fatal("an export was taken and is still due")
	}
}

func TestSpecsAreSealedToTheExtraRecipientsAndOpenOffline(t *testing.T) {
	t.Parallel()
	a, _, now := backedUp(t)
	offline, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	s := EtcdBackupSettings{
		Target: "minio", EveryHours: 6, Keep: 3, By: "root@pam", Since: *now,
		SpecRecipients: []string{offline.Recipient().String()},
	}
	if err = a.ConfigureEtcdBackups(context.Background(), &s, "AKID", "secret", passphrase, false); err != nil {
		t.Fatal(err)
	}
	sealed, err := a.SealSpecSecret([]byte(`{"k":"dg=="}`))
	if err != nil {
		t.Fatal(err)
	}
	if plain, openErr := OpenSealedSecret(sealed, offline); openErr != nil || string(plain) != `{"k":"dg=="}` {
		t.Fatalf("the offline key opens %q, %v", plain, openErr)
	}
	if plain, openErr := a.OpenSpecSecret(sealed); openErr != nil || string(plain) != `{"k":"dg=="}` {
		t.Fatalf("the appliance key opens %q, %v", plain, openErr)
	}
	if _, openErr := OpenSealedSecret(sealed, stranger); !errors.Is(openErr, ErrWrongSpecKey) {
		t.Fatalf("a stranger's key: %v", openErr)
	}
	if st := a.EtcdBackups(); st.Settings == nil || !slices.Equal(st.Settings.SpecRecipients, s.SpecRecipients) {
		t.Fatalf("settings %+v", st.Settings)
	}
}

func distinctKeys(t *testing.T, n int) []string {
	t.Helper()
	keys := make([]string, n)
	for i := range keys {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = id.Recipient().String()
	}
	return keys
}

func TestSpecRecipientsAreValidated(t *testing.T) {
	t.Parallel()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	good := id.Recipient().String()
	for name, keys := range map[string][]string{
		"a secret key":    {id.String()},
		"not a key":       {"age1pq1nonsense"},
		"empty":           {""},
		"a duplicate":     {good, good},
		"too many":        distinctKeys(t, maxSpecRecipients+1),
		"an ssh key":      {"ssh-ed25519 AAAA"},
		"surrounding gap": {" " + good},
	} {
		s := EtcdBackupSettings{Target: "minio", EveryHours: 6, Keep: 3, SpecRecipients: keys}
		if err := s.Validate([]BackupTarget{{Name: "minio"}}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	s := EtcdBackupSettings{Target: "minio", EveryHours: 6, Keep: 3, SpecRecipients: []string{good}}
	if err := s.Validate([]BackupTarget{{Name: "minio"}}); err != nil {
		t.Errorf("a valid key was refused: %v", err)
	}
}

func TestImportRestoresWhatTheExportCarried(t *testing.T) {
	t.Parallel()
	a, store, now := backedUp(t)
	ctx := context.Background()
	configure(t, a, *now)
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	sealedSecret, err := a.SealSpecSecret([]byte(`{"token":"aHVudGVy"}`))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	fresh, talos := freshAppliance(t, store)
	if _, err = fresh.OpenSpecSecret(sealedSecret); !errors.Is(err, ErrNoSpecKey) {
		t.Fatalf("a new appliance without the key opened a Secret: %v", err)
	}
	if _, err = fresh.ImportState(ctx, bundle, "not the export passphrase"); !errors.Is(err, ErrExportPassphrase) {
		t.Fatalf("wrong export passphrase: %v", err)
	}
	if fresh.HasState() || fresh.SavedSettings() != nil {
		t.Fatal("a refused import left files behind")
	}
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	if !fresh.HasState() || fresh.SavedSettings() == nil || fresh.EtcdBackups().Settings == nil || fresh.EtcdBackups().ExportDue {
		t.Fatalf("imported state %+v", fresh.EtcdBackups())
	}
	if opened, openErr := fresh.OpenSpecSecret(sealedSecret); openErr != nil || string(opened) != `{"token":"aHVudGVy"}` {
		t.Fatalf("the imported appliance opens the Secret as %q, %v", opened, openErr)
	}
	list, err := fresh.ListEtcdSnapshots(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("snapshots after the import: %v, %v", list, err)
	}
	if err = fresh.RestoreEtcd(ctx, list[0].Name, passphrase, ticket()); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, fresh); j.State != "succeeded" || !bytes.Equal(talos.restored, etcdDatabase()) {
		t.Fatalf("restore on the imported appliance: %+v", j)
	}
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); !errors.Is(err, ErrHasState) {
		t.Fatalf("import over a state: %v", err)
	}
}

// The export carries the state's key, sealed while a passphrase is required.
func TestExportCarriesTheStateKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, store, now := backedUp(t)
	configure(t, a, *now)
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := freshAppliance(t, store)
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	if kept, readErr := os.ReadFile(fresh.stateKeyPath()); readErr != nil || string(kept) != passphrase || fresh.PassphraseNeeded() {
		t.Fatalf("imported key %q, %v", kept, readErr)
	}

	if err = a.RequirePassphrase(ctx, "", hardened); err != nil {
		t.Fatal(err)
	}
	if bundle, err = a.ExportState(ctx, hardened, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	fresh, _ = freshAppliance(t, store)
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(fresh.stateKeyPath()); !errors.Is(statErr, os.ErrNotExist) || !fresh.PassphraseRequired() {
		t.Fatalf("a required passphrase did not hold after the import: %v", statErr)
	}
	if _, err = fresh.Credential(ctx, hardened, "talosconfig"); err != nil {
		t.Fatalf("the imported sealed key: %v", err)
	}
}

// An import that fails after the keys leaves no state, so a retry is not refused.
func TestImportWritesTheStateLast(t *testing.T) {
	t.Parallel()
	a, store, now := backedUp(t)
	ctx := context.Background()
	configure(t, a, *now)
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := freshAppliance(t, store)
	if err = os.MkdirAll(fresh.exportFile(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err == nil {
		t.Fatal("the import succeeded over a blocked export record")
	}
	if fresh.HasState() {
		t.Fatal("a failed import left a state, which refuses the retry")
	}
	if err = os.Remove(fresh.exportFile()); err != nil {
		t.Fatal(err)
	}
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatalf("the retry: %v", err)
	}
}

func TestImportRefusesATamperedOrForeignFile(t *testing.T) {
	t.Parallel()
	a, store, now := backedUp(t)
	ctx := context.Background()
	configure(t, a, *now)
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	for name, mangled := range map[string][]byte{
		"empty":   nil,
		"garbage": []byte("this is not an export"),
		"cut":     bundle[:len(bundle)/2],
		"body":    flip(bundle, len(bundle)-20),
		"header":  flip(bundle, 100),
	} {
		fresh, _ := freshAppliance(t, store)
		if _, err := fresh.ImportState(ctx, mangled, exportPassphrase); !errors.Is(err, ErrExportDamaged) {
			t.Errorf("%s: %v", name, err)
		}
		if fresh.HasState() {
			t.Errorf("%s: the refused import left a state", name)
		}
	}
}

func flip(b []byte, at int) []byte {
	out := slices.Clone(b)
	out[at] ^= 0xff
	return out
}

// tracedTalos records, when it restores, which applies had run: the order is what is tested.
type tracedTalos struct {
	fakeManagementTalos

	tofuLog string
	applies []string
}

func (f *tracedTalos) Restore(ctx context.Context, admin []byte, nodes []string, open func() (io.ReadCloser, error), log func(string)) error {
	f.applies = appliesIn(f.tofuLog)
	return f.fakeManagementTalos.Restore(ctx, admin, nodes, open, log)
}

// appliesIn lists the applies the fake OpenTofu ran, in order, each by the arguments of the plan it
// applied, which carry its targets.
func appliesIn(log string) []string {
	raw, _ := os.ReadFile(filepath.Clean(log))
	var calls [][]string
	for line := range strings.SplitSeq(string(raw), "\n") {
		var rec struct {
			Args []string `json:"args"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && len(rec.Args) > 0 {
			calls = append(calls, rec.Args)
		}
	}
	plans := appliedPlans(calls)
	out := make([]string, 0, len(plans))
	for _, plan := range plans {
		out = append(out, strings.Join(plan, " "))
	}
	return out
}

// leasedTalos puts the management cluster's lease back at a generation when it restores etcd.
type leasedTalos struct {
	fakeManagementTalos

	cluster *fake.Clientset
}

func (f *leasedTalos) Restore(ctx context.Context, admin []byte, nodes []string, open func() (io.ReadCloser, error), log func(string)) error {
	cm := &corev1.ConfigMap{Name: leaseConfigMap, Namespace: interfaceNamespace, Data: map[string]string{"generation": "3"}}
	if _, err := f.cluster.CoreV1().ConfigMaps(interfaceNamespace).Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		return err
	}
	return f.fakeManagementTalos.Restore(ctx, admin, nodes, open, log)
}

func TestRecreateAdoptsTheRestoredClustersLease(t *testing.T) {
	t.Parallel()
	a, _, now := backedUp(t)
	ctx := context.Background()
	configure(t, a, *now)
	taken, err := a.TakeEtcdSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cluster := fake.NewClientset()
	a.ManagementClient = func([]byte) (kubernetes.Interface, error) { return cluster, nil }
	a.Talos = &leasedTalos{cluster: cluster}
	if err = os.Remove(a.leasePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var ready bool
	if err = a.RecreateManagement(ctx, taken.Name, passphrase, nil, nil, ticket(), func(context.Context, []byte) error { ready = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" || !ready {
		t.Fatalf("recreate %+v, ready %v", j, ready)
	}
	if local, remote := a.localGeneration(), clusterGeneration(t, cluster); local != 4 || remote != 4 {
		t.Fatalf("generations: local %d, cluster %d, want both 4", local, remote)
	}
}

func TestRecreateMakesTheVMsBeforeTheRestoreAndAppliesWholeAfter(t *testing.T) {
	t.Parallel()
	a, _, now := backedUp(t)
	ctx := context.Background()
	configure(t, a, *now)
	taken, err := a.TakeEtcdSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	traced := &tracedTalos{tofuLog: filepath.Join(a.Dir, "fake-tofu.log")}
	a.Talos = traced
	var kubeconfig []byte
	ready := func(_ context.Context, k []byte) error { kubeconfig = k; return nil }

	if err = a.RecreateManagement(ctx, "../identity.age", passphrase, nil, nil, ticket(), ready); err == nil {
		t.Fatal("recreated from something that is no snapshot")
	}
	requirePassphrase(t, a)
	if err = a.RecreateManagement(ctx, taken.Name, "wrong passphrase, long enough", nil, nil, ticket(), ready); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if err = a.RecreateManagement(ctx, taken.Name, passphrase, nil, nil, ticket(), ready); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	if j.State != "succeeded" || len(kubeconfig) == 0 {
		t.Fatalf("recreate %+v, kubeconfig %q", j, kubeconfig)
	}
	if len(traced.applies) != 1 || !strings.Contains(traced.applies[0], "-target=module.management.proxmox_virtual_environment_vm.node") ||
		!strings.Contains(traced.applies[0], "-target=module.management.module.talos_node_0") {
		t.Fatalf("before the restore, applies were %q: only the VMs and nodes belong there", traced.applies)
	}
	all := appliesIn(traced.tofuLog)
	if len(all) != 2 || strings.Contains(all[1], "-target") {
		t.Fatalf("applies in all: %q, want the targeted one, then a whole one", all)
	}
}

func TestExportIsDueAfterTheStatePassphraseChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, _, now := backedUp(t)
	configure(t, a, *now)
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ExportState(ctx, passphrase, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name string
		do   func() error
	}{
		{"required", func() error { return a.RequirePassphrase(ctx, "", hardened) }},
		{"removed", func() error { return a.KeepStateKey(ctx, hardened) }},
	}
	for _, s := range steps {
		if a.EtcdBackups().ExportDue {
			t.Fatalf("an export is due before the passphrase is %s", s.name)
		}
		if err := s.do(); err != nil {
			t.Fatal(err)
		}
		if !a.EtcdBackups().ExportDue {
			t.Fatalf("the export stays current after the passphrase is %s", s.name)
		}
		if _, err := a.ExportState(ctx, hardened, exportPassphrase); err != nil {
			t.Fatal(err)
		}
	}
}

// An install with only the backup volume exports and imports like one with a target, and the new
// appliance recovers from the volume.
func TestVolumeOnlyInstallExportsAndImportsAndRecovers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	a, vol, bucket := volumeAppliance(t, &now)
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if !a.EtcdBackups().ExportDue {
		t.Fatal("the export is not due for an install with only the volume")
	}
	if err := a.setLocalGeneration(5); err != nil {
		t.Fatal(err)
	}
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(bundle, []byte(a.volumeBackupKeys().Recipient)) {
		t.Fatal("the bundle is not encrypted")
	}
	if a.EtcdBackups().ExportDue {
		t.Fatal("the export is still due after it was taken")
	}
	fresh, talos := freshAppliance(t, bucket)
	fresh.OpenVolume = func(context.Context) (provisioner.ObjectStore, error) { return vol, nil }
	fresh.Now = func() time.Time { return now }
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	if fresh.volumeBackupKeys() == nil || fresh.localGeneration() != 5 {
		t.Fatalf("imported volume keys %v, generation %d", fresh.volumeBackupKeys(), fresh.localGeneration())
	}
	if err = fresh.RecoverManagement(passphrase, nil, nil, ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, fresh); j.State != StateSucceeded || !bytes.Equal(talos.restored, etcdDatabase()) {
		t.Fatalf("recovery %s: %s", j.State, j.Error)
	}
}

// The import writes the lease, so the apply the docs name next is not refused as stale.
func TestImportWritesTheLeaseSoTheNextApplyIsNotRefused(t *testing.T) {
	t.Parallel()
	a, store, now := backedUp(t)
	ctx := t.Context()
	configure(t, a, *now)
	if err := a.setLocalGeneration(3); err != nil {
		t.Fatal(err)
	}
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := freshAppliance(t, store)
	if err = os.Remove(fresh.leasePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if fresh.localGeneration() != 0 {
		t.Fatal("a new appliance starts with a generation")
	}
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	if g := fresh.localGeneration(); g != 3 {
		t.Fatalf("the imported generation is %d, so an apply against a cluster at 3 is refused as stale", g)
	}
}
