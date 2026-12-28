package appliance

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// stopsPuts fails every Put after the first n, as a crash halfway through a re-seal does.
type stopsPuts struct {
	provisioner.ObjectStore

	left int
}

func (s *stopsPuts) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error) {
	if s.left <= 0 {
		return 0, errors.New("the target went away")
	}
	s.left--
	return s.ObjectStore.Put(ctx, key, r, meta)
}

func specOf(t *testing.T, name string, seal provisioner.SecretSealer) []byte {
	t.Helper()
	c := &clusterv1.Cluster{Name: name, Namespace: "default"}
	secret := &corev1.Secret{
		Name:      name + "-token",
		Namespace: "default",
		Data:      map[string][]byte{"token": []byte("hunter2")},
	}
	raw, err := provisioner.ClusterSpecYAML(c, []client.Object{secret}, seal)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func specBuilder(t *testing.T, name string) func(provisioner.SecretSealer) ([]byte, error) {
	t.Helper()
	return func(seal provisioner.SecretSealer) ([]byte, error) { return specOf(t, name, seal), nil }
}

func specKeyOf(t *testing.T, a *Appliance) *provisioner.AgeKey {
	t.Helper()
	id, err := a.specIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// requireOpensOnlyWith fails unless every stored spec opens with want and with none of the others.
func requireOpensOnlyWith(t *testing.T, store *memoryStore, want age.Identity, others ...age.Identity) {
	t.Helper()
	n := 0
	for key, raw := range store.objects {
		if path := provisioner.ClusterSpecFile; len(key) < len(path) || key[len(key)-len(path):] != path {
			continue
		}
		n++
		secrets, err := provisioner.ParseSpecSecrets(raw)
		if err != nil || len(secrets) != 1 {
			t.Fatalf("%s: %v, %d secrets", key, err, len(secrets))
		}
		plain, err := OpenSealedSecret(secrets[0].Sealed, want)
		if err != nil || !bytes.Contains(plain, []byte("aHVudGVyMg==")) {
			t.Fatalf("%s does not open with the wanted key: %q, %v", key, plain, err)
		}
		for _, other := range others {
			if _, err = OpenSealedSecret(secrets[0].Sealed, other); !errors.Is(err, ErrWrongSpecKey) {
				t.Fatalf("%s still opens with another key: %v", key, err)
			}
		}
	}
	if n == 0 {
		t.Fatal("no spec is stored")
	}
}

func storeSpecs(t *testing.T, a *Appliance, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := a.StoreClusterSpec(context.Background(), "default", n, specBuilder(t, n)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheSpecOfAnEarlierClusterOfTheNameIsKeptOnce(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	key := ""
	put := func(uid, value string) {
		t.Helper()
		build := func(seal provisioner.SecretSealer) ([]byte, error) {
			c := &clusterv1.Cluster{Name: "web", Namespace: "default", UID: types.UID(uid), Labels: map[string]string{"v": value}}
			return provisioner.ClusterSpecYAML(c, nil, seal)
		}
		if err := a.StoreClusterSpec(t.Context(), "default", "web", build); err != nil {
			t.Fatal(err)
		}
		for k := range store.objects {
			if strings.HasSuffix(k, "default.web/"+provisioner.ClusterSpecFile) && !strings.Contains(k, "earlier") {
				key = k
			}
		}
	}
	put("uid-1", "a")
	put("uid-1", "b")
	if _, kept := store.objects[provisioner.EarlierClusterSpecKey(key)]; kept {
		t.Fatal("a change of the same cluster made an earlier copy")
	}
	first := string(store.objects[key])
	put("uid-2", "c")
	put("uid-2", "d")
	if got := string(store.objects[provisioner.EarlierClusterSpecKey(key)]); got != first {
		t.Errorf("the earlier cluster's spec:\n%s\nwant:\n%s", got, first)
	}
}

func TestAStoredSpecWithoutAUIDIsOfTheClusterMadeBeforeIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		made   time.Duration
		copied bool
	}{"made before it was stored": {-time.Hour, false}, "made after it was stored": {time.Hour, true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, store, at := backedUp(t)
			configure(t, a, *at)
			put := func(uid types.UID, made time.Time) {
				build := func(seal provisioner.SecretSealer) ([]byte, error) {
					c := &clusterv1.Cluster{Name: "web", Namespace: "default", UID: uid, CreationTimestamp: metav1.NewTime(made)}
					return provisioner.ClusterSpecYAML(c, nil, seal)
				}
				if err := a.StoreClusterSpec(t.Context(), "default", "web", build); err != nil {
					t.Fatal(err)
				}
			}
			put("", time.Time{})
			put("uid-1", time.Now().Add(tc.made))
			copied := false
			for key := range store.objects {
				copied = copied || strings.Contains(key, "earlier")
			}
			if copied != tc.copied {
				t.Errorf("copied aside = %v", copied)
			}
		})
	}
}

func TestRotatingTheSpecKeyReSealsEverySpecAndRetiresTheOldKey(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	storeSpecs(t, a, "one", "two", "three")
	old := specKeyOf(t, a)
	before, err := a.currentBackups()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.RotateSpecKey(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireOpensOnlyWith(t, store, specKeyOf(t, a), old)
	if _, err = os.Stat(a.retiringKeyFile()); !os.IsNotExist(err) {
		t.Fatalf("the old key is kept: %v", err)
	}
	after, err := a.currentBackups()
	if err != nil {
		t.Fatal(err)
	}
	if exportFingerprint(before, nil) == exportFingerprint(after, nil) {
		t.Fatal("the export fingerprint did not change")
	}
}

func TestSpecKeyRotationStoppedHalfwayIsFinishedByTheNextRun(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	storeSpecs(t, a, "one", "two", "three", "four")
	old := specKeyOf(t, a)
	open := a.OpenStore
	a.OpenStore = func(target *provisioner.BackupTarget, cred map[string][]byte) (provisioner.ObjectStore, error) {
		s, err := open(target, cred)
		return &stopsPuts{ObjectStore: s, left: 2}, err
	}
	if _, err := a.RotateSpecKey(context.Background()); err == nil {
		t.Fatal("a stopped rotation reported success")
	}
	fresh := specKeyOf(t, a)
	for key, raw := range store.objects {
		secrets, _ := provisioner.ParseSpecSecrets(raw)
		for i := range secrets {
			if _, err := OpenSealedSecret(secrets[i].Sealed, old, fresh); err != nil {
				t.Fatalf("%s opens with neither key: %v", key, err)
			}
		}
	}
	a.OpenStore = open
	if _, err := a.RotateSpecKey(context.Background()); err != nil {
		t.Fatal(err)
	}
	if specKeyOf(t, a).String() != fresh.String() {
		t.Fatal("the next run made yet another key")
	}
	requireOpensOnlyWith(t, store, fresh, old)
}

func TestSpecBuiltBeforeARotationFinishedIsStoredSealedToTheNewKey(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	storeSpecs(t, a, "one")
	old := specKeyOf(t, a)
	// The caller has read its objects and starts to store. A whole rotation runs before the store
	// takes its lock, so the key the caller saw is gone.
	build := specBuilder(t, "late")
	if _, err := a.RotateSpecKey(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.StoreClusterSpec(context.Background(), "default", "late", build); err != nil {
		t.Fatal(err)
	}
	requireOpensOnlyWith(t, store, specKeyOf(t, a), old)
}

func TestRemovingASpecRecipientReSealsTheStoredSpecs(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	leaver, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	s := EtcdBackupSettings{
		Target: "minio", EveryHours: 6, Keep: 3, By: "root@pam", Since: *at,
		SpecRecipients: []string{leaver.Recipient().String()},
	}
	if err = a.ConfigureEtcdBackups(context.Background(), &s, "AKID", "secret", passphrase, false); err != nil {
		t.Fatal(err)
	}
	storeSpecs(t, a, "one", "two")
	requireOpensOnlyWith(t, store, leaver)
	s.SpecRecipients = nil
	if err = a.ConfigureEtcdBackups(context.Background(), &s, "AKID", "secret", passphrase, false); err != nil {
		t.Fatal(err)
	}
	requireOpensOnlyWith(t, store, specKeyOf(t, a), leaver)
}

func TestExportTakenMidRotationOpensEverySpecAndImportFinishesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	storeSpecs(t, a, "one", "two", "three", "four")
	old := specKeyOf(t, a)
	open := a.OpenStore
	a.OpenStore = func(target *provisioner.BackupTarget, cred map[string][]byte) (provisioner.ObjectStore, error) {
		s, err := open(target, cred)
		return &stopsPuts{ObjectStore: s, left: 2}, err
	}
	if _, err := a.RotateSpecKey(ctx); err == nil {
		t.Fatal("a stopped rotation reported success")
	}
	if !a.EtcdBackups().SpecKeyPending {
		t.Fatal("the unfinished rotation is not shown")
	}
	fresh := specKeyOf(t, a)
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	next, _ := freshAppliance(t, store)
	if _, err = next.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	for key, raw := range store.objects {
		secrets, _ := provisioner.ParseSpecSecrets(raw)
		for i := range secrets {
			if _, err = next.OpenSpecSecret(secrets[i].Sealed); err != nil {
				t.Fatalf("%s does not open on the new appliance: %v", key, err)
			}
		}
	}
	if _, err = next.RotateSpecKey(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(next.retiringKeyFile()); !os.IsNotExist(err) {
		t.Fatalf("the old key is kept: %v", err)
	}
	requireOpensOnlyWith(t, store, specKeyOf(t, next), old)
	if specKeyOf(t, next).String() != fresh.String() {
		t.Fatal("the imported rotation made yet another key")
	}
}

func TestSpecNoKnownKeyOpensIsSkippedAndTheOldKeyRetired(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	storeSpecs(t, a, "one", "two")
	stranger, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	seal := func(plain []byte) (string, error) { return a.sealToRecipients(provisioner.NewAgeKey(stranger), plain) }
	foreign := specOf(t, "foreign", seal)
	var foreignKey string
	for key := range store.objects {
		foreignKey = strings.Replace(key, "default.one", "default.foreign", 1)
		if foreignKey != key {
			break
		}
	}
	store.objects[foreignKey] = foreign
	old := specKeyOf(t, a)
	unreadable, err := a.RotateSpecKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(unreadable) != 1 || unreadable[0] != foreignKey {
		t.Fatalf("unreadable specs %v, want %s", unreadable, foreignKey)
	}
	if _, err = os.Stat(a.retiringKeyFile()); !os.IsNotExist(err) {
		t.Fatalf("the old key is kept: %v", err)
	}
	if !bytes.Equal(store.objects[foreignKey], foreign) {
		t.Fatal("the unreadable spec was changed")
	}
	delete(store.objects, foreignKey)
	requireOpensOnlyWith(t, store, specKeyOf(t, a), old)
}

func TestSpecWriteFailureStillKeepsTheOldKey(t *testing.T) {
	t.Parallel()
	a, _, at := backedUp(t)
	configure(t, a, *at)
	storeSpecs(t, a, "one")
	open := a.OpenStore
	a.OpenStore = func(target *provisioner.BackupTarget, cred map[string][]byte) (provisioner.ObjectStore, error) {
		s, err := open(target, cred)
		return &stopsPuts{ObjectStore: s}, err
	}
	if _, err := a.RotateSpecKey(context.Background()); err == nil {
		t.Fatal("a failed write reported success")
	}
	if _, err := os.Stat(a.retiringKeyFile()); err != nil {
		t.Fatalf("the old key is gone: %v", err)
	}
}

func TestImportOfAnExportOlderThanAKeyReplacementSaysHowManySpecsAreClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	storeSpecs(t, a, "one", "two")
	older, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.RotateSpecKey(ctx); err != nil {
		t.Fatal(err)
	}
	next, _ := freshAppliance(t, store)
	unreadable, err := next.ImportState(ctx, older, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if unreadable != 2 {
		t.Fatalf("%d specs reported unreadable, want 2", unreadable)
	}
	newer, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := freshAppliance(t, store)
	if unreadable, err = again.ImportState(ctx, newer, exportPassphrase); err != nil || unreadable != 0 {
		t.Fatalf("a current export: %d unreadable, %v", unreadable, err)
	}
}

// failsSpecPuts fails every Put of a stored spec while fail is set.
type failsSpecPuts struct {
	provisioner.ObjectStore

	fail bool
}

func (s *failsSpecPuts) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error) {
	if s.fail && strings.HasSuffix(key, provisioner.ClusterSpecFile) {
		return 0, errors.New("the target went away")
	}
	return s.ObjectStore.Put(ctx, key, r, meta)
}

func TestSameRequestFinishesAReSealAfterARemovedRecipientFailed(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	leaver, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	s := EtcdBackupSettings{
		Target: "minio", EveryHours: 6, Keep: 3, By: "root@pam", Since: *at,
		SpecRecipients: []string{leaver.Recipient().String()},
	}
	if err = a.ConfigureEtcdBackups(context.Background(), &s, "AKID", "secret", passphrase, false); err != nil {
		t.Fatal(err)
	}
	storeSpecs(t, a, "one")
	open := a.OpenStore
	failing := &failsSpecPuts{fail: true}
	a.OpenStore = func(target *provisioner.BackupTarget, cred map[string][]byte) (provisioner.ObjectStore, error) {
		failing.ObjectStore, err = open(target, cred)
		return failing, err
	}
	s.SpecRecipients = nil
	if err = a.ConfigureEtcdBackups(context.Background(), &s, "AKID", "secret", passphrase, false); err == nil {
		t.Fatal("a failed re-seal reported success")
	}
	failing.fail = false
	if err = a.ConfigureEtcdBackups(context.Background(), &s, "AKID", "secret", passphrase, false); err != nil {
		t.Fatal(err)
	}
	requireOpensOnlyWith(t, store, specKeyOf(t, a), leaver)
}

func TestExportReadsTheKeyPairWhileARotationStartHoldsTheLock(t *testing.T) {
	t.Parallel()
	a, _, at := backedUp(t)
	configure(t, a, *at)
	storeSpecs(t, a, "one")
	done := make(chan struct{})
	a.specMu.Lock()
	go func() {
		defer close(done)
		if _, err := a.currentBackups(); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
		t.Fatal("the export read the keys while a rotation held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	a.specMu.Unlock()
	<-done
}

func TestFirstSealsRunTogetherMakeOneRecoveryKey(t *testing.T) {
	t.Parallel()
	a, _, _ := backedUp(t)
	const n = 32
	sealed := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			s, err := a.SealSpecSecret([]byte("x"))
			if err != nil {
				t.Error(err)
			}
			sealed[i] = s
		})
	}
	wg.Wait()
	for i, s := range sealed {
		if _, err := a.OpenSpecSecret(s); err != nil {
			t.Fatalf("seal %d is not opened by the key left behind: %v", i, err)
		}
	}
}

func TestRetiringKeyStaysWhileAnUnreadableSpecHasSecretsOnlyItOpens(t *testing.T) {
	t.Parallel()
	a, store, at := backedUp(t)
	configure(t, a, *at)
	storeSpecs(t, a, "one")
	stranger, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	seal := func(plain []byte) (string, error) {
		calls++
		if calls == 1 {
			return a.SealSpecSecret(plain)
		}
		return a.sealToRecipients(provisioner.NewAgeKey(stranger), plain)
	}
	c := &clusterv1.Cluster{Name: "mixed", Namespace: "default"}
	objs := []client.Object{
		&corev1.Secret{Name: "a", Namespace: "default", Data: map[string][]byte{"k": []byte("v")}},
		&corev1.Secret{Name: "b", Namespace: "default", Data: map[string][]byte{"k": []byte("v")}},
	}
	raw, err := provisioner.ClusterSpecYAML(c, objs, seal)
	if err != nil {
		t.Fatal(err)
	}
	var mixedKey string
	for key := range store.objects {
		mixedKey = strings.Replace(key, "default.one", "default.mixed", 1)
		if mixedKey != key {
			break
		}
	}
	store.objects[mixedKey] = raw
	unreadable, err := a.RotateSpecKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(unreadable) != 1 || unreadable[0] != mixedKey {
		t.Fatalf("unreadable specs %v, want %s", unreadable, mixedKey)
	}
	if _, err = os.Stat(a.retiringKeyFile()); err != nil {
		t.Fatalf("the old key is gone though a Secret needs it: %v", err)
	}
}
