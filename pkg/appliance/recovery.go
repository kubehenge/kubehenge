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

const EtcdBackupWarningSnooze = 30 * 24 * time.Hour

const exportVersion = 1

var (
	ErrExportPassphrase = errors.New("the passphrase does not open the export")
	ErrExportDamaged    = errors.New("the file is no export of this appliance's state, or it was changed")
	ErrHasState         = errors.New("this appliance has a management cluster already. Import into a new appliance")
	ErrNoWarning        = errors.New("the management cluster's etcd is backed up, or there is no management cluster")
)

type EtcdBackupWarning struct {
	Dismissal *WarningDismissal `json:"dismissal,omitempty"`
}

type WarningDismissal struct {
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Until time.Time `json:"until"`
}

func (w *EtcdBackupWarning) Shown() bool { return w != nil && w.Dismissal == nil }

func (a *Appliance) dismissalFile() string { return a.etcdBackupFile("warning-dismissed.json") }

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

type exportBundle struct {
	Version        int             `json:"version"`
	Created        time.Time       `json:"created"`
	Talosconfig    string          `json:"talosconfig"`
	State          []byte          `json:"state"`
	Settings       json.RawMessage `json:"settings"`
	Backups        exportBackups   `json:"backups"`
	Lease          int             `json:"lease,omitempty"`
	StateKey       string          `json:"stateKey,omitempty"`
	SealedStateKey []byte          `json:"sealedStateKey,omitempty"`
}

type exportBackups struct {
	Settings        EtcdBackupSettings `json:"settings"`
	Keys            etcdBackupKeys     `json:"keys"`
	Target          BackupTarget       `json:"target"`
	Volume          *volumeBackupKeys  `json:"volume,omitempty"`
	SpecKey         string             `json:"specKey,omitempty"`
	RetiringSpecKey string             `json:"retiringSpecKey,omitempty"`
	Locations       []exportLocation   `json:"locations,omitempty"`
	sealedKey       []byte
}

type exportRecord struct {
	At          time.Time `json:"at"`
	Fingerprint string    `json:"fingerprint"`
}

func (a *Appliance) exportFile() string { return a.etcdBackupFile("export.json") }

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

		Locations []exportLocation `json:"locations,omitempty"`
	}{b.Settings.Target, b.Keys.AccessKeyID, b.Keys.SecretAccessKey, b.Keys.Recipient, b.Target, b.SpecKey, b.RetiringSpecKey, b.Settings.SpecRecipients, b.sealedKey, applied, volume, b.Locations})
	if err != nil {
		raw = fmt.Appendf(nil, "%+v", b)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (a *Appliance) currentBackups() (*exportBackups, error) {
	locations, err := a.exportLocations()
	if err != nil {
		return nil, err
	}
	s, err := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if volume := a.volumeBackupKeys(); errors.Is(err, fs.ErrNotExist) && volume != nil {
		return &exportBackups{Volume: volume, Locations: locations}, nil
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
	b := &exportBackups{Settings: *s, Keys: *keys, Target: targetOf(saved.BackupTargets, s.Target), Volume: a.volumeBackupKeys(), Locations: locations}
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

func (a *Appliance) ExportState(ctx context.Context, statePassphrase, exportPassphrase string) ([]byte, error) {
	if err := ValidPassphrase(exportPassphrase); err != nil {
		return nil, fmt.Errorf("export %w", err)
	}
	s, _ := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if s == nil && a.volumeBackupKeys() == nil {
		return nil, ErrNoEtcdBackups
	}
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
	if keys.Recipient != "" {
		if err := a.importTalosconfig(ctx, b, &keys); err != nil {
			return err
		}
	}
	return WriteFileAtomic(filepath.Join(a.workdir(), "terraform.tfstate"), b.State)
}

func (a *Appliance) importBackups(b *exportBackups) error {
	if err := a.importLocations(b.Locations); err != nil {
		return err
	}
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

func recreateTargets(nodes int) []string {
	// The account module too: OpenTofu refuses a targeted run that leaves a moved resource out.
	return []string{"-target=" + moduleAddress + "module.account", "-target=" + nodeVMAddress, fmt.Sprintf("-target=%smodule.talos_node_%d", moduleAddress, max(nodes, 1)-1)}
}

type RecreateRequest struct {
	Snapshot string   `json:"snapshot"`
	Nodes    []string `json:"nodes,omitempty"`
}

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
	return a.applyPlanned(ctx, j, env, r.ticket, a.moveCheck(j, r.ticket, r.settings, nil, change), r.targets...)
}
