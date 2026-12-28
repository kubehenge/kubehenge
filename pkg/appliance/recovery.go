package appliance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"filippo.io/age"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// EtcdBackupWarningSnooze is how long an administrator can silence the warning that the management
// cluster's etcd is not backed up.
const EtcdBackupWarningSnooze = 30 * 24 * time.Hour

// exportVersion is the layout of the export bundle.
const exportVersion = 1

// The ways an export or an import is refused.
var (
	// ErrExportPassphrase is an export the passphrase does not open.
	ErrExportPassphrase = errors.New("the passphrase does not open the export")
	// ErrExportDamaged is a file that is no export, or an export that was changed.
	ErrExportDamaged = errors.New("the file is no export of this appliance's state, or it was changed")
	// ErrHasState refuses an import over a state the appliance holds.
	ErrHasState = errors.New("this appliance has a management cluster already. Import into a new appliance")
	// ErrNoWarning is a dismissal asked for while nothing is warned of.
	ErrNoWarning = errors.New("the management cluster's etcd is backed up, or there is no management cluster")
)

// EtcdBackupWarning stands while the management cluster runs without etcd backups. Every cluster's
// backup keys, CAs and kubeconfigs live only in that etcd.
type EtcdBackupWarning struct {
	// Dismissal is set while an administrator has silenced the warning.
	Dismissal *WarningDismissal `json:"dismissal,omitempty"`
}

// WarningDismissal records who silenced the warning, when, and until when.
type WarningDismissal struct {
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Until time.Time `json:"until"`
}

// Shown tells whether the warning is to be shown and told.
func (w *EtcdBackupWarning) Shown() bool { return w != nil && w.Dismissal == nil }

func (a *Appliance) dismissalFile() string { return a.etcdBackupFile("warning-dismissed.json") }

// etcdBackupWarning is the warning that stands now, nil when the backups go to a target or the
// backup volume, or there is no management cluster.
func (a *Appliance) etcdBackupWarning(st *EtcdBackupStatus) *EtcdBackupWarning {
	if st.Settings != nil || st.Volume != nil || !a.Ready() {
		return nil
	}
	w := &EtcdBackupWarning{}
	if d, err := readJSONFile[WarningDismissal](a.dismissalFile()); err == nil && a.now().Before(d.Until) {
		w.Dismissal = d
	}
	return w
}

// DismissEtcdBackupWarning silences the warning for EtcdBackupWarningSnooze and records who did it.
func (a *Appliance) DismissEtcdBackupWarning(by string) error {
	if a.etcdBackupWarning(&EtcdBackupStatus{Settings: a.EtcdBackups().Settings}) == nil {
		return ErrNoWarning
	}
	if err := os.MkdirAll(a.etcdBackupDir(), privateDir); err != nil {
		return fmt.Errorf("recording the dismissal: %w", err)
	}
	now := a.now()
	return writeJSONFile(a.dismissalFile(), WarningDismissal{By: by, At: now, Until: now.Add(EtcdBackupWarningSnooze)})
}

// exportBundle is what an export holds: what a new appliance needs to take over the management
// cluster and restore its etcd. It carries the state's key, or where a passphrase is required the
// key sealed with that passphrase, which then opens the state with the bundle's own passphrase.
type exportBundle struct {
	Version int       `json:"version"`
	Created time.Time `json:"created"`
	// Talosconfig is the management cluster's admin talosconfig, which reaches its nodes with
	// Kubernetes down.
	Talosconfig string `json:"talosconfig"`
	// State is OpenTofu's encrypted state of the management cluster.
	State []byte `json:"state"`
	// Settings are the last applied settings.
	Settings json.RawMessage `json:"settings"`
	Backups  exportBackups   `json:"backups"`
	// Lease is the generation of the last apply the state knows, so that the apply after an import
	// is not refused as older than the management cluster's.
	Lease int `json:"lease,omitempty"`
	// StateKey opens the state, and SealedStateKey is it sealed with the required passphrase. An
	// export carries one of them.
	StateKey       string `json:"stateKey,omitempty"`
	SealedStateKey []byte `json:"sealedStateKey,omitempty"`
}

// exportBackups are the etcd backups' settings, the target and its access key, and the backup
// volume's keys. An install with only the volume has the volume's alone.
type exportBackups struct {
	Settings EtcdBackupSettings `json:"settings"`
	Keys     etcdBackupKeys     `json:"keys"`
	Target   BackupTarget       `json:"target"`
	Volume   *volumeBackupKeys  `json:"volume,omitempty"`
	// SpecKey is the recovery key that opens the Secrets in the stored cluster specs.
	SpecKey string `json:"specKey,omitempty"`
	// RetiringSpecKey is the key a rotation replaced, which still opens specs not yet re-sealed.
	RetiringSpecKey string `json:"retiringSpecKey,omitempty"`
	// sealedKey is the state key sealed with the required passphrase, kept out of the bundle's
	// backups part. Only the fingerprint reads it.
	sealedKey []byte
}

// exportRecord is what was last exported, to tell a later change of the settings.
type exportRecord struct {
	At          time.Time `json:"at"`
	Fingerprint string    `json:"fingerprint"`
}

func (a *Appliance) exportFile() string { return a.etcdBackupFile("export.json") }

// exportFingerprint identifies the settings an export carries and an import restores: the target,
// its access key, the schedule's target, the snapshots' recipients, the state key's passphrase and
// the applied settings, whose bytes are the settings.json the export carries.
func exportFingerprint(b *exportBackups, applied []byte) string {
	var volume string
	if b.Volume != nil {
		volume = b.Volume.Recipient
	}
	raw, err := json.Marshal(struct {
		Schedule        string       `json:"schedule"`
		AccessKeyID     string       `json:"accessKeyId"`
		SecretAccessKey string       `json:"secretAccessKey"`
		Recipient       string       `json:"recipient"`
		Target          BackupTarget `json:"target"`
		SpecKey         string       `json:"specKey"`
		RetiringSpecKey string       `json:"retiringSpecKey"`
		SpecRecipients  []string     `json:"specRecipients"`
		SealedKey       []byte       `json:"sealedKey"`
		Applied         []byte       `json:"applied"`
		Volume          string       `json:"volume"`
	}{b.Settings.Target, b.Keys.AccessKeyID, b.Keys.SecretAccessKey, b.Keys.Recipient, b.Target, b.SpecKey, b.RetiringSpecKey, b.Settings.SpecRecipients, b.sealedKey, applied, volume})
	if err != nil {
		// Strings and plain structs always marshal. Distinct input still gives a distinct value.
		raw = fmt.Appendf(nil, "%+v", b)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// currentBackups reads the backups' settings as an export would carry them, without opening the
// target.
func (a *Appliance) currentBackups() (*exportBackups, error) {
	s, err := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if volume := a.volumeBackupKeys(); errors.Is(err, fs.ErrNotExist) && volume != nil {
		return &exportBackups{Volume: volume}, nil
	}
	if err != nil {
		return nil, err
	}
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if err != nil {
		return nil, err
	}
	saved := a.SavedSettings()
	if saved == nil {
		return nil, errors.New("there are no saved settings")
	}
	b := &exportBackups{Settings: *s, Keys: *keys, Target: targetOf(saved.BackupTargets, s.Target), Volume: a.volumeBackupKeys()}
	// A rotation start writes both key files under the lock, so they are read as a pair.
	a.specMu.Lock()
	if raw, err := os.ReadFile(a.specKeyFile()); err == nil {
		b.SpecKey = strings.TrimSpace(string(raw))
	}
	if old, ok := a.retiringSpecIdentity(); ok {
		b.RetiringSpecKey = old.String()
	}
	a.specMu.Unlock()
	if sealed, err := os.ReadFile(a.sealedStateKeyPath()); err == nil {
		b.sealedKey = sealed
	}
	return b, nil
}

// exportDue tells whether the backups work and an export of the settings now was not taken yet.
// It is judged after a backup succeeded, since an export without a snapshot restores nothing. Once
// the recovery key exists it is due at once, since the stored Secrets open only with that key and
// an appliance lost before an export locks them for good. With only the backup volume it is due
// from the first apply, since the volume's keys live nowhere else.
func (a *Appliance) exportDue(st *EtcdBackupStatus) (bool, *time.Time) {
	var at *time.Time
	rec, _ := readJSONFile[exportRecord](a.exportFile())
	if rec != nil {
		at = &rec.At
	}
	if st.Settings == nil && st.Volume == nil {
		return false, at
	}
	now, err := a.currentBackups()
	if err != nil {
		return false, at
	}
	applied, err := os.ReadFile(filepath.Join(a.workdir(), "settings.json"))
	if err != nil {
		return false, at
	}
	stale := rec == nil || rec.Fingerprint != exportFingerprint(now, applied)
	if now.SpecKey != "" || st.Settings == nil {
		return stale, at
	}
	return st.Last != nil && stale, at
}

// ExportState makes the export bundle, encrypted with exportPassphrase. The state passphrase is
// needed only where one is required.
func (a *Appliance) ExportState(ctx context.Context, statePassphrase, exportPassphrase string) ([]byte, error) {
	if err := ValidPassphrase(exportPassphrase); err != nil {
		return nil, fmt.Errorf("export %w", err)
	}
	s, _ := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if s == nil && a.volumeBackupKeys() == nil {
		return nil, ErrNoEtcdBackups
	}
	// The export carries the recovery key, so that a new appliance opens the stored specs. They
	// are stored in a target only.
	if s != nil {
		if _, err := a.ensureSpecIdentity(); err != nil {
			return nil, err
		}
	}
	backups, err := a.currentBackups()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoEtcdBackups
	}
	if err != nil {
		return nil, err
	}
	key, err := a.statePassphrase(ctx, statePassphrase)
	if err != nil {
		return nil, err
	}
	talosconfig, err := a.stateCredential(ctx, key, talosconfigName)
	if err != nil {
		return nil, err
	}
	state, err := os.ReadFile(filepath.Join(a.workdir(), "terraform.tfstate"))
	if err != nil {
		return nil, fmt.Errorf("reading the state: %w", err)
	}
	settings, err := os.ReadFile(filepath.Join(a.workdir(), "settings.json"))
	if err != nil {
		return nil, fmt.Errorf("reading the settings: %w", err)
	}
	bundle := exportBundle{
		Version: exportVersion, Created: a.now().UTC(), Talosconfig: string(talosconfig), State: state, Settings: settings, Backups: *backups, StateKey: key, Lease: a.localGeneration(),
	}
	if sealedKey, readErr := os.ReadFile(a.sealedStateKeyPath()); readErr == nil {
		bundle.StateKey, bundle.SealedStateKey = "", sealedKey
	}
	plain, err := json.Marshal(bundle)
	if err != nil {
		return nil, fmt.Errorf("encoding the export: %w", err)
	}
	sealed, err := a.sealWith(exportPassphrase, plain)
	if err != nil {
		return nil, err
	}
	rec := exportRecord{At: a.now().UTC(), Fingerprint: exportFingerprint(backups, settings)}
	if err := writeJSONFile(a.exportFile(), rec); err != nil {
		return nil, err
	}
	return sealed, nil
}

func (a *Appliance) sealWith(passphrase string, plain []byte) ([]byte, error) {
	to, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, fmt.Errorf("encrypting the export: %w", err)
	}
	if a.KeyWorkFactor > 0 {
		to.SetWorkFactor(a.KeyWorkFactor)
	}
	var out bytes.Buffer
	w, err := age.Encrypt(&out, to)
	if err == nil {
		_, err = w.Write(plain)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("encrypting the export: %w", err)
	}
	return out.Bytes(), nil
}

func openBundle(sealed []byte, passphrase string) (*exportBundle, error) {
	with, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, fmt.Errorf("opening the export: %w", err)
	}
	r, err := age.Decrypt(bytes.NewReader(sealed), with)
	var none *age.NoIdentityMatchError
	switch {
	case errors.As(err, &none):
		return nil, ErrExportPassphrase
	case err != nil:
		return nil, ErrExportDamaged
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, ErrExportDamaged
	}
	var b exportBundle
	if err := json.Unmarshal(plain, &b); err != nil || b.Version != exportVersion || len(b.State) == 0 || (b.Backups.Keys.Recipient == "" && b.Backups.Volume == nil) {
		return nil, ErrExportDamaged
	}
	return &b, nil
}

// ImportState puts an export's state, settings and backup access into a new appliance, so that it
// reaches the management cluster and restores its etcd from the snapshots in the target. It
// returns how many stored specs the imported keys cannot open, as an export older than the last
// spec key replacement leaves them. That never fails the import.
func (a *Appliance) ImportState(ctx context.Context, sealed []byte, exportPassphrase string) (int, error) {
	if err := a.importBundle(ctx, sealed, exportPassphrase); err != nil {
		return 0, err
	}
	return a.unreadableSpecs(ctx), nil
}

func (a *Appliance) importBundle(ctx context.Context, sealed []byte, exportPassphrase string) error {
	if a.HasState() || a.Ready() {
		return ErrHasState
	}
	if err := a.Idle(); err != nil {
		return err
	}
	b, err := openBundle(sealed, exportPassphrase)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		return fmt.Errorf("preparing the management cluster's folder: %w", err)
	}
	if err := os.MkdirAll(a.etcdBackupDir(), privateDir); err != nil {
		return fmt.Errorf("preparing the backups' folder: %w", err)
	}
	// The settings go first: a restore reads the target from them. The state goes last, as its
	// presence tells a retry that the import finished.
	if err := WriteFileAtomic(filepath.Join(a.workdir(), "settings.json"), b.Settings); err != nil {
		return err
	}
	keys := b.Backups.Keys
	if err := a.importBackups(&b.Backups); err != nil {
		return err
	}
	if err := a.importSpecKey(b.Backups.SpecKey, b.Backups.RetiringSpecKey); err != nil {
		return err
	}
	if err := a.importStateKey(b); err != nil {
		return err
	}
	b.Backups.sealedKey = b.SealedStateKey
	if b.Lease > 0 {
		if err := a.setLocalGeneration(b.Lease); err != nil {
			return err
		}
	}
	if err := writeJSONFile(a.exportFile(), exportRecord{At: b.Created, Fingerprint: exportFingerprint(&b.Backups, b.Settings)}); err != nil {
		return err
	}
	// The snapshots' talosconfig is made again when the nodes answer. Until then a restore, which
	// reads the admin talosconfig from the state, works without it.
	if keys.Recipient != "" {
		if err := a.importTalosconfig(ctx, b, &keys); err != nil {
			return err
		}
	}
	return WriteFileAtomic(filepath.Join(a.workdir(), "terraform.tfstate"), b.State)
}

// importBackups keeps the target's access and the settings that name it, where the export carried
// a target, and the backup volume's keys, where it carried those.
func (a *Appliance) importBackups(b *exportBackups) error {
	if b.Keys.Recipient != "" {
		if err := writeJSONFile(a.etcdBackupFile("keys.json"), b.Keys); err != nil {
			return err
		}
		if err := writeJSONFile(a.etcdBackupFile("settings.json"), b.Settings); err != nil {
			return err
		}
	}
	if b.Volume != nil {
		return writeJSONFile(a.etcdBackupFile("volume.json"), b.Volume)
	}
	return nil
}

// importTalosconfig keeps the snapshots' talosconfig an export carried, when it can be sealed.
func (a *Appliance) importTalosconfig(ctx context.Context, b *exportBundle, keys *etcdBackupKeys) error {
	if a.Talos == nil {
		return nil
	}
	talosconfig, err := a.etcdBackupCredential(ctx, []byte(b.Talosconfig), keys)
	if err != nil {
		return nil //nolint:nilerr // made again when the nodes answer
	}
	if err := WriteFileAtomic(a.etcdBackupFile(talosconfigName), talosconfig); err != nil {
		return err
	}
	return writeJSONFile(a.etcdBackupFile("keys.json"), keys)
}

// importStateKey keeps the state's key an export carried, in the open or sealed as it was kept. A
// key this appliance kept before opens no other state, so it goes either way.
func (a *Appliance) importStateKey(b *exportBundle) error {
	for _, p := range []string{a.stateKeyPath(), a.sealedStateKeyPath()} {
		if err := removeFile(p); err != nil {
			return err
		}
	}
	switch {
	case len(b.SealedStateKey) > 0:
		return WriteFileAtomic(a.sealedStateKeyPath(), b.SealedStateKey)
	case b.StateKey != "":
		return WriteFileAtomic(a.stateKeyPath(), []byte(b.StateKey))
	}
	return nil
}

// importSpecKey keeps the recovery key an export carried. An export made before there was one
// carries none.
func (a *Appliance) importSpecKey(key, retiring string) error {
	if key == "" {
		return nil
	}
	if retiring != "" {
		if err := WriteFileAtomic(a.retiringKeyFile(), []byte(retiring)); err != nil {
			return err
		}
	}
	return WriteFileAtomic(a.specKeyFile(), []byte(key))
}

// recreateTargets are the module's addresses an apply creates the VMs and configures the nodes
// with, and nothing after: the cluster's bootstrap and health, which cannot finish on nodes whose
// etcd is empty. Each node's module waits for the one before, so naming the last names them all.
func recreateTargets(nodes int) []string {
	return []string{"-target=" + nodeVMAddress, fmt.Sprintf("-target=%smodule.talos_node_%d", moduleAddress, max(nodes, 1)-1)}
}

// RecreateRequest is what a recreation of the management cluster was started with.
type RecreateRequest struct {
	Snapshot string   `json:"snapshot"`
	Nodes    []string `json:"nodes,omitempty"`
}

// RecreateManagement makes the management cluster's VMs again and restores its etcd from a
// snapshot into them. It checks the snapshot first, then applies the module for the VMs and the
// nodes' configuration only, restores etcd, and applies the module whole so that the cluster is
// bootstrapped as recorded, healthy and reachable. A whole apply first would wait out the health
// read on nodes with no etcd, and a restore first has no nodes to reach. ready is called with the
// interface's kubeconfig as for Apply.
func (a *Appliance) RecreateManagement(ctx context.Context, name, passphrase string, nodes, placed []string, ticket *pve.Ticket, ready func(ctx context.Context, kubeconfig []byte) error, adjust ...func(*Settings)) error {
	if !provisioner.ValidSnapshotName(name) {
		return fmt.Errorf("%q is no snapshot's name", name)
	}
	if a.Talos == nil {
		return errors.New("this appliance does not reach Talos nodes")
	}
	settings := a.SavedSettings()
	if settings == nil || !a.HasState() {
		return errors.New("there is no management cluster state to recreate it from: import an export first")
	}
	settings.change(adjust)
	settings, err := settings.onNodes(nodes, placed)
	if err != nil {
		return err
	}
	passphrase, err = a.statePassphrase(ctx, passphrase)
	if err != nil {
		return err
	}
	acc, err := a.etcdRestoreAccess(ctx, passphrase)
	if err != nil {
		return err
	}
	r := &recreation{
		name: name, passphrase: passphrase, ticket: ticket, settings: settings, setup: acc.setup, folder: acc.folder, admin: acc.admin, nodes: acc.nodes,
		targets: recreateTargets(len(settings.Nodes)), ready: ready,
	}
	//nolint:contextcheck // the run outlives the request that starts it
	return a.startIn(&a.job, sessionRunner(ticket), "recreate", RecreateRequest{Snapshot: name, Nodes: nodes}, func(ctx context.Context, j *Job) error {
		if err := a.stopEtcdSnapshot(ctx, j); err != nil {
			return err
		}
		return a.recreate(ctx, j, r)
	})
}

// onNodes is the settings with the given nodes, which the member rule checks against the live
// nodes of the VMs that remain. No nodes keeps the settings.
func (s *Settings) onNodes(nodes, placed []string) (*Settings, error) {
	if len(nodes) == 0 {
		return s, nil
	}
	next := *s
	next.Nodes = slices.Clone(nodes)
	if err := next.ValidateAgainst(s); err != nil {
		return nil, err
	}
	if err := next.KeepsFixed(s, placed); err != nil {
		return nil, err
	}
	return &next, nil
}

// recreation is everything a recreation of the management cluster was started with.
type recreation struct {
	name, passphrase, folder string
	ticket                   *pve.Ticket
	settings                 *Settings
	setup                    *backupSetup
	admin                    []byte
	nodes, targets           []string
	ready                    func(ctx context.Context, kubeconfig []byte) error
}

func (a *Appliance) recreate(ctx context.Context, j *Job, r *recreation) error {
	j.Add("Checking the snapshot " + r.name)
	file, err := a.fetchEtcdSnapshot(ctx, r.setup, r.folder, r.name, r.passphrase)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file) }()
	if err = a.applyVMs(ctx, j, r); err != nil {
		return err
	}
	open := func() (io.ReadCloser, error) { return os.Open(file) } //nolint:gosec // the appliance's own file
	j.Add("Restoring the management cluster's etcd from " + r.name)
	if err = a.Talos.Restore(ctx, r.admin, r.nodes, open, j.Add); err != nil {
		return fmt.Errorf("restoring etcd: %w", err)
	}
	if err = a.adoptRestoredLease(ctx, j, r); err != nil {
		return err
	}
	j.Add("Applying the management cluster whole")
	kubeconfig, err := a.run(ctx, j, r.settings, r.passphrase, r.ticket)
	if err != nil {
		return err
	}
	if err = r.ready(ctx, kubeconfig); err != nil {
		return fmt.Errorf("the management cluster is up, but the interface cannot use it: %w", err)
	}
	return nil
}

// adoptRestoredLease takes the generation the restored etcd holds, since the administrator chose
// this snapshot on purpose. Without it the whole apply refuses the restored cluster as newer.
func (a *Appliance) adoptRestoredLease(ctx context.Context, j *Job, r *recreation) error {
	env, err := a.env(r.passphrase, ticketAuth(r.ticket))
	if err != nil {
		return err
	}
	kube, err := a.clusterOf(ctx, env)
	if err != nil || kube == nil {
		return err
	}
	return a.waitAdoptLease(ctx, j, kube)
}

// waitAdoptLease retries the read, since the API answers only some time after etcd is back.
func (a *Appliance) waitAdoptLease(ctx context.Context, j *Job, kube kubernetes.Interface) error {
	j.Add("Waiting for the management cluster's API")
	var last error
	err := wait.PollUntilContextTimeout(ctx, restoredAPIPoll, restoredAPITimeout, true, func(ctx context.Context) (bool, error) {
		_, last = a.adoptClusterLease(ctx, kube)
		return last == nil, nil
	})
	if err != nil {
		if last == nil {
			last = err
		}
		return fmt.Errorf("the restored management cluster's API did not answer within %s: %w", restoredAPITimeout, last)
	}
	return nil
}

var (
	restoredAPIPoll    = 5 * time.Second
	restoredAPITimeout = 10 * time.Minute
)

// applyVMs applies the module for the VMs and the nodes' configuration only. It claims no lease:
// the management cluster that holds it is gone, and the whole apply after the restore claims it.
func (a *Appliance) applyVMs(ctx context.Context, j *Job, r *recreation) error {
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		return fmt.Errorf("preparing the module's working directory: %w", err)
	}
	ids, err := a.vmIDRange(ctx, r.ticket, r.settings)
	if err != nil {
		return err
	}
	change, err := a.checkNodes(ctx, j, r.ticket, r.settings, nil)
	if err != nil {
		return err
	}
	if err = a.writeConfig(r.settings, ids); err != nil {
		return err
	}
	env, err := a.env(r.passphrase, ticketAuth(r.ticket))
	if err != nil {
		return err
	}
	if err = a.init(ctx, j, env); err != nil {
		return err
	}
	if err = a.forgetGone(ctx, j, env, change, false); err != nil {
		return err
	}
	j.Add("Making the VMs and configuring the nodes")
	return a.applyPlanned(ctx, j, env, r.ticket, r.targets...)
}
