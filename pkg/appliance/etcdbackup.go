package appliance

import (
	"bytes"
	"context"
	"encoding/base64"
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

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	DefaultEtcdBackupHours  = 6
	DefaultEtcdBackupKeep   = 28
	maxEtcdBackupHours      = 168
	maxEtcdBackupKeep       = 500
	etcdBackupRetry         = 15 * time.Minute
	etcdBackupCredentialTTL = 365 * 24 * time.Hour
	etcdBackupRenewWithin   = 30 * 24 * time.Hour
	etcdBackupRenewEvery    = 24 * time.Hour
	etcdBackupTimeout       = 30 * time.Minute
)

var ErrNoEtcdBackups = errors.New("backups of the management cluster's etcd are not set up")

var ErrEtcdSnapshotTaking = errors.New("a snapshot is being taken already")

var ErrEtcdRecovering = errors.New("the management cluster is being recovered. Take a snapshot once that has finished")

var ErrEtcdRemoving = errors.New("the management cluster is being removed")

var snapshotRefusals = map[string]error{
	"recover": ErrEtcdRecovering, "recreate": ErrEtcdRecovering, "etcd-restore": ErrEtcdRecovering,
	"remove": ErrEtcdRemoving,
}

type snapshotRun struct {
	done      chan struct{}
	cancel    context.CancelCauseFunc
	cancelled bool
}

var errSnapshotStopped = errors.New("the etcd snapshot was stopped for a recovery or a removal")

func snapshotStopped(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errSnapshotStopped)
}

func (a *Appliance) stopEtcdSnapshot(ctx context.Context, j *Job) error {
	a.mu.Lock()
	run := a.snapshot
	if run != nil {
		run.cancelled = true
		if run.cancel != nil {
			run.cancel(errSnapshotStopped)
		}
	}
	a.mu.Unlock()
	if run == nil {
		return nil
	}
	j.Add("Stopping the etcd snapshot under way")
	select {
	case <-run.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the etcd snapshot under way did not stop: %w", ctx.Err())
	}
}

type TalosAccess interface {
	BackupConfig(ctx context.Context, admin []byte, address string, ttl time.Duration) ([]byte, error)
	Snapshot(ctx context.Context, talosconfig []byte, nodes []string) (io.ReadCloser, error)
	EtcdData(ctx context.Context, admin []byte, nodes []string) (bool, error)
	Restore(ctx context.Context, admin []byte, nodes []string, open func() (io.ReadCloser, error), log func(string)) error
	StartFirstEtcd(ctx context.Context, admin []byte, nodes []string, starts map[string]provisioner.EtcdStart, record func() error, log func(string))
}

type EtcdBackupSettings struct {
	Target         string    `json:"target"`
	EveryHours     int       `json:"everyHours"`
	Keep           int       `json:"keep"`
	By             string    `json:"by,omitempty"`
	Since          time.Time `json:"since"`
	SpecRecipients []string  `json:"specRecipients,omitempty"`
}

const maxSpecRecipients = 8

func (s *EtcdBackupSettings) Validate(targets []BackupTarget) error {
	var errs []error
	if !slices.ContainsFunc(targets, func(t BackupTarget) bool { return t.Name == s.Target }) {
		errs = append(errs, fmt.Errorf("target: %q is not one of the backup targets", s.Target))
	}
	if s.EveryHours < 1 || s.EveryHours > maxEtcdBackupHours {
		errs = append(errs, fmt.Errorf("every: 1 to %d hours", maxEtcdBackupHours))
	}
	if s.Keep < 1 || s.Keep > maxEtcdBackupKeep {
		errs = append(errs, fmt.Errorf("keep: 1 to %d snapshots", maxEtcdBackupKeep))
	}
	if len(s.SpecRecipients) > maxSpecRecipients {
		errs = append(errs, fmt.Errorf("specRecipients: at most %d keys", maxSpecRecipients))
	}
	for i, key := range s.SpecRecipients {
		if _, err := age.ParseHybridRecipient(key); err != nil {
			errs = append(errs, fmt.Errorf("specRecipients: %q is not an age public key (age1pq1...)", key))
		} else if slices.Contains(s.SpecRecipients[:i], key) {
			errs = append(errs, fmt.Errorf("specRecipients: %s is given twice", key))
		}
	}
	return errors.Join(errs...)
}

type EtcdBackupStatus struct {
	Settings       *EtcdBackupSettings       `json:"settings,omitempty"`
	Last           *provisioner.EtcdSnapshot `json:"last,omitempty"`
	Next           *time.Time                `json:"next,omitempty"`
	Error          string                    `json:"error,omitempty"`
	Failed         *time.Time                `json:"failed,omitempty"`
	Taking         bool                      `json:"taking,omitempty"`
	Warning        *EtcdBackupWarning        `json:"warning,omitempty"`
	ExportDue      bool                      `json:"exportDue,omitempty"`
	ExportedAt     *time.Time                `json:"exportedAt,omitempty"`
	SpecKey        bool                      `json:"specKey,omitempty"`
	SpecKeyPending bool                      `json:"specKeyPending,omitempty"`
	SnapshotKey    bool                      `json:"snapshotKey,omitempty"`
	Volume         *VolumeBackupStatus       `json:"volume,omitempty"`
	Where          *BackupSummary            `json:"summary,omitempty"`
}

type etcdBackupKeys struct {
	AccessKeyID     string    `json:"accessKeyID"`
	SecretAccessKey string    `json:"secretAccessKey"`
	Recipient       string    `json:"recipient"`
	Nodes           []string  `json:"nodes"`
	FollowsTarget   bool      `json:"followsTarget,omitempty"`
	SetAt           time.Time `json:"setAt,omitzero"`
}

type etcdBackupRecord struct {
	Last   *provisioner.EtcdSnapshot `json:"last,omitempty"`
	Error  string                    `json:"error,omitempty"`
	Failed *time.Time                `json:"failed,omitempty"`
}

func (a *Appliance) etcdBackupDir() string { return filepath.Join(a.Dir, "etcd-backup") }

func (a *Appliance) etcdBackupFile(name string) string { return filepath.Join(a.etcdBackupDir(), name) }

func readJSONFile[T any](path string) (*T, error) {
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err //nolint:wrapcheck // callers tell a missing file from others
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return &v, nil
}

func writeJSONFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s: %w", path, err)
	}
	return WriteFileAtomic(path, raw)
}

func (a *Appliance) EtcdBackups() *EtcdBackupStatus {
	st := &EtcdBackupStatus{}
	st.Settings, _ = readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if rec, err := readJSONFile[etcdBackupRecord](a.etcdBackupFile("status.json")); err == nil {
		st.Last, st.Error, st.Failed = rec.Last, rec.Error, rec.Failed
	}
	if st.Settings != nil {
		next := nextEtcdBackup(st, a.now())
		st.Next = &next
	}
	a.mu.Lock()
	st.Taking = a.snapshot != nil
	a.mu.Unlock()
	st.Volume = a.VolumeBackups()
	st.Warning = a.etcdBackupWarning(st)
	st.ExportDue, st.ExportedAt = a.exportDue(st)
	_, keyErr := os.Stat(a.specKeyFile())
	st.SpecKey = keyErr == nil
	_, st.SpecKeyPending = a.retiringSpecIdentity()
	_, copyErr := os.Stat(a.etcdBackupFile(snapshotKeyName))
	st.SnapshotKey = st.Settings != nil || st.Volume != nil || copyErr == nil
	if sum := st.Summary(); len(sum.Where) > 0 {
		st.Where = sum
	}
	return st
}

func nextEtcdBackup(st *EtcdBackupStatus, now time.Time) time.Time {
	next := st.Settings.Since
	if st.Last != nil {
		last := st.Last.Time
		if last.After(now) {
			last = now
		}
		next = last.Add(time.Duration(st.Settings.EveryHours) * time.Hour)
	}
	if st.Failed != nil && (st.Last == nil || st.Failed.After(st.Last.Time)) {
		next = later(next, st.Failed.Add(etcdBackupRetry))
	}
	return next
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (a *Appliance) EtcdBackupDue(now time.Time) bool {
	st := a.EtcdBackups()
	due := (st.Settings != nil && !now.Before(*st.Next)) || a.volumeBackupDue(now)
	return due && !st.Taking && a.Idle() == nil
}

func (a *Appliance) ConfigureEtcdBackups(ctx context.Context, s *EtcdBackupSettings, accessKeyID, secretAccessKey, passphrase string, useTargetKey bool) error {
	saved := a.SavedSettings()
	if saved == nil {
		return errors.New("there is no management cluster yet")
	}
	if err := s.Validate(saved.BackupTargets); err != nil {
		return err
	}
	accessKeyID, secretAccessKey = strings.TrimSpace(accessKeyID), strings.TrimSpace(secretAccessKey)
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	old, _ := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	was := a.SpecRecipients()
	keys, err := a.configuredKeys(ctx, s.Target, accessKeyID, secretAccessKey, useTargetKey, old)
	if err != nil {
		return err
	}
	passphrase, err = a.statePassphrase(ctx, passphrase)
	if err != nil {
		return err
	}
	admin, err := a.stateCredential(ctx, passphrase, talosconfigName)
	if err != nil {
		return err
	}
	talosconfig, err := a.etcdBackupCredential(ctx, admin, keys)
	if err != nil {
		return err
	}
	target := targetOf(saved.BackupTargets, s.Target)
	store, err := a.openEtcdStore(&target, keys)
	if err != nil {
		return err
	}
	identity, err := etcdIdentity(ctx, store, target.Prefix, passphrase, a.KeyWorkFactor)
	if err != nil {
		return err
	}
	keys.Recipient = identity.Recipient().String()
	sealed, err := sealIdentity(identity, passphrase, a.KeyWorkFactor)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(a.etcdBackupDir(), privateDir); err != nil {
		return fmt.Errorf("keeping the backups' settings: %w", err)
	}
	if err = WriteFileAtomic(a.etcdBackupFile(talosconfigName), talosconfig); err != nil {
		return err
	}
	if err = writeJSONFile(a.etcdBackupFile("keys.json"), keys); err != nil {
		return err
	}
	if err = WriteFileAtomic(a.etcdBackupFile(snapshotKeyName), sealed); err != nil {
		return err
	}
	return a.applyEtcdBackupSettings(ctx, s, was)
}

func (a *Appliance) configuredKeys(ctx context.Context, target, id, secret string, useTargetKey bool, old *etcdBackupKeys) (*etcdBackupKeys, error) {
	missing := errors.New("access key: both its ID and its secret are needed, or set one on the backup target")
	switch {
	case id != "" && secret != "":
		return &etcdBackupKeys{AccessKeyID: id, SecretAccessKey: secret}, nil
	case id != "" || secret != "":
		return nil, missing
	case old != nil && !old.FollowsTarget && !useTargetKey:
		return &etcdBackupKeys{AccessKeyID: old.AccessKeyID, SecretAccessKey: old.SecretAccessKey}, nil
	}
	keys, err := a.targetKeys(ctx, target)
	if err == nil {
		return keys, nil
	}
	if was, readErr := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json")); old != nil && old.FollowsTarget && readErr == nil && was.Target == target {
		return old, nil
	}
	if errors.Is(err, ErrNoTargetKey) {
		return nil, missing
	}
	return nil, err
}

func (a *Appliance) applyEtcdBackupSettings(ctx context.Context, s *EtcdBackupSettings, was []string) error {
	replace, err := a.specKeyCannotMix(s.SpecRecipients)
	if err != nil {
		return err
	}
	reseal := replace || a.specResealDue(was, s.SpecRecipients)
	if reseal {
		if err = WriteFileAtomic(a.etcdBackupFile("spec-reseal.pending"), nil); err != nil {
			return err
		}
	}
	if replace {
		if err = a.beginSpecRotation(); err != nil {
			return err
		}
	}
	if err = writeJSONFile(a.etcdBackupFile("settings.json"), s); err != nil {
		return err
	}
	if !reseal {
		return nil
	}
	if _, err = a.resealSpecs(ctx); err != nil {
		return fmt.Errorf("stored specs are still sealed to the old keys, send the request again or rotate the recovery key to finish: %w", err)
	}
	if err := os.Remove(a.etcdBackupFile("spec-reseal.pending")); err != nil {
		return fmt.Errorf("finishing the re-seal: %w", err)
	}
	return nil
}

func (a *Appliance) specKeyCannotMix(recipients []string) (bool, error) {
	if len(recipients) == 0 {
		return false, nil
	}
	id, err := a.specIdentity()
	if errors.Is(err, ErrNoSpecKey) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !id.PostQuantum(), nil
}

func (a *Appliance) specResealDue(was, now []string) bool {
	_, err := os.Stat(a.etcdBackupFile("spec-reseal.pending"))
	return err == nil || slices.ContainsFunc(was, func(k string) bool { return !slices.Contains(now, k) })
}

func (a *Appliance) etcdBackupCredential(ctx context.Context, admin []byte, keys *etcdBackupKeys) ([]byte, error) {
	if a.Talos == nil {
		return nil, errors.New("this appliance does not reach Talos nodes")
	}
	nodes, err := provisioner.TalosEndpoints(admin)
	if err != nil {
		return nil, fmt.Errorf("the management cluster's talosconfig: %w", err)
	}
	keys.Nodes = nodes
	var errs []error
	for _, node := range nodes {
		raw, err := a.Talos.BackupConfig(ctx, admin, node, etcdBackupCredentialTTL)
		if err == nil {
			return raw, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func (a *Appliance) renewEtcdBackupCredential(ctx context.Context, admin []byte) error {
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	talosconfig, err := a.etcdBackupCredential(ctx, admin, keys)
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(a.etcdBackupFile(talosconfigName), talosconfig); err != nil {
		return err
	}
	return writeJSONFile(a.etcdBackupFile("keys.json"), keys)
}

func (a *Appliance) EtcdBackupCredentialExpires() time.Time {
	bucket, volume := a.bucketBackupCredentialExpires(), a.volumeBackupCredentialExpires()
	if bucket.IsZero() || !volume.IsZero() && volume.Before(bucket) {
		return volume
	}
	return bucket
}

func (a *Appliance) bucketBackupCredentialExpires() time.Time {
	raw, _ := os.ReadFile(a.etcdBackupFile(talosconfigName))
	return CredentialsExpire(nil, raw)
}

func (a *Appliance) volumeBackupCredentialExpires() time.Time {
	raw, _ := os.ReadFile(a.etcdBackupFile(volumeTalosconfig))
	return CredentialsExpire(nil, raw)
}

func (a *Appliance) renewEtcdBackupWhenDue(ctx context.Context, now time.Time) error {
	due := func(expires time.Time) bool {
		return !expires.IsZero() && expires.Sub(now) < etcdBackupRenewWithin
	}
	bucketDue, volumeDue := due(a.bucketBackupCredentialExpires()), due(a.volumeBackupCredentialExpires())
	if !bucketDue && !volumeDue {
		return nil
	}
	if a.Idle() != nil || a.PassphraseNeeded() {
		return nil //nolint:nilerr // a run is going or the owner holds the passphrase: nothing to try now
	}
	a.mu.Lock()
	tooSoon := now.Sub(a.etcdRenewTried) < etcdBackupRenewEvery
	if !tooSoon {
		a.etcdRenewTried = now
	}
	a.mu.Unlock()
	if tooSoon {
		return nil
	}
	key, err := a.statePassphrase(ctx, "")
	if err != nil {
		return err
	}
	admin, err := a.stateCredential(ctx, key, talosconfigName)
	if err != nil {
		return err
	}
	var errs []error
	if bucketDue {
		errs = append(errs, a.renewEtcdBackupCredential(ctx, admin))
	}
	if volumeDue {
		errs = append(errs, a.renewVolumeBackupCredential(ctx, admin))
	}
	return errors.Join(errs...)
}

func (a *Appliance) EtcdBackupKeysStored() bool {
	_, err := os.Stat(a.etcdBackupFile("keys.json"))
	return err == nil
}

func (a *Appliance) StopEtcdBackups() error {
	var errs []error
	for _, name := range []string{"settings.json", "keys.json", talosconfigName, "status.json"} {
		if err := os.Remove(a.etcdBackupFile(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func targetOf(targets []BackupTarget, name string) BackupTarget {
	i := slices.IndexFunc(targets, func(t BackupTarget) bool { return t.Name == name })
	if i < 0 {
		return BackupTarget{Name: name}
	}
	return targets[i]
}

func (a *Appliance) OpenTarget(t *provisioner.BackupTarget, credential map[string][]byte) (provisioner.ObjectStore, error) { //nolint:ireturn // an OpenStore
	if a.Dir == "" {
		return provisioner.OpenTarget(t, credential) //nolint:wrapcheck // the target's own errors name it
	}
	return provisioner.OpenTargetVia(&SavedTransport{Dir: a.Dir, ProxmoxURL: a.ProxmoxURL, ExtraCA: t.CACertificate}, t, credential) //nolint:wrapcheck // as above
}

func (a *Appliance) openEtcdStore(t *BackupTarget, keys *etcdBackupKeys) (provisioner.ObjectStore, error) { //nolint:ireturn // the store OpenStore makes
	open := a.OpenStore
	if open == nil {
		open = a.OpenTarget
	}
	checksums := !t.NoChecksums
	store, err := open(&provisioner.BackupTarget{
		Name: t.Name, Endpoint: t.Endpoint, Bucket: t.Bucket, Region: t.Region, Prefix: t.Prefix,
		CACertificate: t.CACertificate, Checksums: &checksums, NoSSEC: t.NoSSEC, AllowHTTP: t.AllowHTTP,
	}, map[string][]byte{"accessKeyID": []byte(keys.AccessKeyID), "secretAccessKey": []byte(keys.SecretAccessKey)})
	if err != nil {
		return nil, fmt.Errorf("target %s: %w", t.Name, err)
	}
	return store, nil
}

func etcdIdentity(ctx context.Context, store provisioner.ObjectStore, prefix, passphrase string, workFactor int) (*provisioner.AgeKey, error) {
	key := provisioner.ManagementEtcdIdentity(prefix)
	r, err := store.Get(ctx, key)
	switch {
	case err == nil:
		defer func() { _ = r.Close() }()
		return openIdentity(r, passphrase)
	case !errors.Is(err, provisioner.ErrNoObject):
		return nil, fmt.Errorf("reading the snapshots' key: %w", err)
	}
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, fmt.Errorf("making the snapshots' key: %w", err)
	}
	sealed, err := sealIdentity(identity, passphrase, workFactor)
	if err != nil {
		return nil, err
	}
	if _, err := store.Put(ctx, key, bytes.NewReader(sealed), nil); err != nil {
		return nil, fmt.Errorf("storing the snapshots' key: %w", err)
	}
	return provisioner.NewAgeKey(identity), nil
}

func sealIdentity(identity fmt.Stringer, passphrase string, workFactor int) ([]byte, error) {
	to, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, fmt.Errorf("encrypting the snapshots' key: %w", err)
	}
	if workFactor > 0 {
		to.SetWorkFactor(workFactor)
	}
	var sealed bytes.Buffer
	w, err := age.Encrypt(&sealed, to)
	if err == nil {
		_, err = io.WriteString(w, identity.String()+"\n")
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("encrypting the snapshots' key: %w", err)
	}
	return sealed.Bytes(), nil
}

func openIdentity(r io.Reader, passphrase string) (*provisioner.AgeKey, error) {
	with, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, fmt.Errorf("opening the snapshots' key: %w", err)
	}
	plain, err := age.Decrypt(r, with)
	if err != nil {
		return nil, errors.New("the passphrase does not open the target's key for the management cluster's snapshots: give the passphrase they were taken with")
	}
	raw, err := io.ReadAll(plain)
	if err != nil {
		return nil, fmt.Errorf("reading the snapshots' key: %w", err)
	}
	identity, err := provisioner.ParseAgeKey(string(raw))
	if err != nil {
		return nil, fmt.Errorf("reading the snapshots' key: %w", err)
	}
	return identity, nil
}

type backupSetup struct {
	settings *EtcdBackupSettings
	keys     *etcdBackupKeys
	target   BackupTarget
	store    provisioner.ObjectStore
}

func (a *Appliance) backupSetup() (*backupSetup, error) {
	s, err := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoEtcdBackups
	}
	if err != nil {
		return nil, err
	}
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if err != nil {
		return nil, fmt.Errorf("the backups' keys: %w", err)
	}
	saved := a.SavedSettings()
	if saved == nil || !slices.ContainsFunc(saved.BackupTargets, func(t BackupTarget) bool { return t.Name == s.Target }) {
		return nil, fmt.Errorf("backup target %s is gone from the settings", s.Target)
	}
	target := targetOf(saved.BackupTargets, s.Target)
	store, err := a.openEtcdStore(&target, keys)
	if err != nil {
		return nil, err
	}
	return &backupSetup{settings: s, keys: keys, target: target, store: store}, nil
}

func (a *Appliance) TakeEtcdSnapshot(ctx context.Context) (*provisioner.EtcdSnapshot, error) {
	if err := a.claimEtcdSnapshot(); err != nil {
		return nil, err
	}
	return a.snapshotEtcd(ctx, nil)
}

func (a *Appliance) TakeScheduledEtcdSnapshot(ctx context.Context, now time.Time) (*provisioner.EtcdSnapshot, error) {
	if err := a.claimEtcdSnapshot(); err != nil {
		return nil, err
	}
	return a.snapshotEtcd(ctx, &now)
}

func (a *Appliance) StartEtcdSnapshot(ctx context.Context) error {
	if err := a.claimEtcdSnapshot(); err != nil {
		return err
	}
	go func() {
		taken, err := a.snapshotEtcd(context.WithoutCancel(ctx), nil)
		switch {
		case a.Log == nil:
		case err != nil:
			a.Log.Error("management cluster snapshot", "error", err)
		default:
			a.Log.Info("management cluster snapshot taken", "snapshot", taken.Name)
		}
	}()
	return nil
}

func (a *Appliance) claimEtcdSnapshot() error {
	if a.EtcdBackups().Settings == nil && a.volumeBackupKeys() == nil {
		return ErrNoEtcdBackups
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job.running() {
		if refusal := snapshotRefusals[a.job.Kind]; refusal != nil {
			return refusal
		}
	}
	if a.snapshot != nil {
		return ErrEtcdSnapshotTaking
	}
	a.snapshot = &snapshotRun{done: make(chan struct{})}
	return nil
}

var ErrNoSnapshotDue = errors.New("no management snapshot is due")

type snapshotPlaces struct {
	vol    *volumeBackupKeys
	b      *backupSetup
	berr   error
	bucket bool
}

func (a *Appliance) placesFor(due *time.Time) (snapshotPlaces, error) {
	p := snapshotPlaces{vol: a.volumeBackupKeys()}
	p.b, p.berr = a.backupSetup()
	p.bucket = !errors.Is(p.berr, ErrNoEtcdBackups)
	if due != nil {
		if !a.volumeBackupDue(*due) {
			p.vol = nil
		}
		if st := a.EtcdBackups(); st.Settings == nil || st.Next == nil || due.Before(*st.Next) {
			p.bucket = false
		}
		if p.vol == nil && !p.bucket {
			return p, ErrNoSnapshotDue
		}
	}
	if p.vol == nil && !p.bucket {
		return p, p.berr
	}
	return p, nil
}

func (a *Appliance) snapshotEtcd(ctx context.Context, due *time.Time) (*provisioner.EtcdSnapshot, error) {
	ctx, finish := a.runSnapshot(ctx)
	defer finish()
	p, err := a.placesFor(due)
	if err != nil {
		return nil, err
	}
	vol, b, berr, bucket := p.vol, p.b, p.berr, p.bucket
	failed := func(err error) {
		if snapshotStopped(ctx) {
			return
		}
		if vol != nil {
			a.volumeBackupFailed(err)
		}
		if bucket {
			a.etcdBackupFailed(err)
		}
	}
	var nodes []string
	credential := talosconfigName
	switch {
	case vol != nil:
		nodes, credential = vol.Nodes, volumeTalosconfig
	case berr != nil:
		failed(berr)
		return nil, berr
	default:
		nodes = b.keys.Nodes
	}
	file, err := a.snapshotToFile(ctx, credential, nodes)
	if err != nil {
		failed(err)
		return nil, err
	}
	defer func() { _ = os.Remove(file) }()
	version := "unknown"
	if applied := a.LastApplied(); applied != nil && applied.Versions["kubernetes"] != "" {
		version = applied.Versions["kubernetes"]
	}
	taken := &provisioner.EtcdSnapshot{Name: provisioner.EtcdSnapshotName(a.now(), version), KubernetesVersion: version, Distribution: "talos"}
	var stored *provisioner.EtcdSnapshot
	var errs []error
	if vol != nil {
		stored, err = a.backUpToVolume(ctx, vol, file, taken)
		errs = append(errs, err)
	}
	if bucket {
		inBucket, err := a.backUpToTarget(ctx, b, berr, file, taken)
		if stored == nil {
			stored = inBucket
		}
		errs = append(errs, err)
	}
	return stored, errors.Join(errs...)
}

func (a *Appliance) runSnapshot(ctx context.Context) (context.Context, func()) {
	ctx, timeout := context.WithTimeout(ctx, etcdBackupTimeout)
	ctx, cancel := context.WithCancelCause(ctx)
	a.mu.Lock()
	run := a.snapshot
	run.cancel = cancel
	if run.cancelled {
		cancel(errSnapshotStopped)
	}
	a.mu.Unlock()
	return ctx, func() {
		cancel(nil)
		timeout()
		a.mu.Lock()
		a.snapshot = nil
		a.mu.Unlock()
		close(run.done)
	}
}

func (a *Appliance) backUpToTarget(ctx context.Context, b *backupSetup, berr error, file string, taken *provisioner.EtcdSnapshot) (*provisioner.EtcdSnapshot, error) {
	if berr != nil {
		a.etcdBackupFailed(berr)
		return nil, berr
	}
	stored, err := storeEtcdSnapshot(ctx, b, file, taken, a.now())
	if err != nil {
		if !snapshotStopped(ctx) {
			a.etcdBackupFailed(err)
		}
		return nil, err
	}
	rec := a.etcdBackupRecord()
	rec.Last, rec.Error, rec.Failed = stored.snap, pruneWarning(stored.pruneErr), nil
	return stored.snap, writeJSONFile(a.etcdBackupFile("status.json"), rec)
}

func (a *Appliance) etcdBackupRecord() *etcdBackupRecord {
	rec, _ := readJSONFile[etcdBackupRecord](a.etcdBackupFile("status.json"))
	if rec == nil {
		rec = &etcdBackupRecord{}
	}
	return rec
}

func (a *Appliance) etcdBackupFailed(err error) {
	rec := a.etcdBackupRecord()
	now := a.now()
	rec.Error, rec.Failed = err.Error(), &now
	if werr := writeJSONFile(a.etcdBackupFile("status.json"), rec); werr != nil && a.Log != nil {
		a.Log.Error("recording a failed etcd backup", "error", werr)
	}
}

func pruneWarning(pruneErr error) string {
	if pruneErr == nil {
		return ""
	}
	return "The snapshot was taken, but " + pruneErr.Error()
}

type storedSnapshot struct {
	snap     *provisioner.EtcdSnapshot
	pruneErr error
}

func storeEtcdSnapshot(ctx context.Context, b *backupSetup, file string, taken *provisioner.EtcdSnapshot, now time.Time) (storedSnapshot, error) {
	snap := *taken
	to, err := provisioner.ParseAgeRecipient(b.keys.Recipient)
	if err != nil {
		return storedSnapshot{}, fmt.Errorf("the snapshots' key: %w", err)
	}
	folder := provisioner.ManagementEtcdFolder(b.target.Prefix)
	if err = storeFile(ctx, b.store, folder, &snap, file, to); err != nil {
		return storedSnapshot{}, fmt.Errorf("storing the snapshot: %w", err)
	}
	var pruneErr error
	if _, err = provisioner.PruneEtcdSnapshots(ctx, b.store, folder, b.settings.Keep, now); err != nil {
		pruneErr = fmt.Errorf("deleting older snapshots: %w", err)
	}
	return storedSnapshot{&snap, pruneErr}, nil
}

func (a *Appliance) ListEtcdSnapshots(ctx context.Context) ([]provisioner.EtcdSnapshot, error) {
	b, err := a.backupSetup()
	if err != nil {
		return nil, err
	}
	list, err := provisioner.ListEtcdSnapshots(ctx, b.store, provisioner.ManagementEtcdFolder(b.target.Prefix))
	if err != nil {
		return nil, fmt.Errorf("target %s: %w", b.target.Name, err)
	}
	return list, nil
}

type EtcdRestoreRequest struct {
	Snapshot string `json:"snapshot"`
}

func (a *Appliance) RestoreEtcd(ctx context.Context, name, passphrase string, ticket *pve.Ticket) error {
	if !provisioner.ValidSnapshotName(name) {
		return fmt.Errorf("%q is no snapshot's name", name)
	}
	if a.Talos == nil {
		return errors.New("this appliance does not reach Talos nodes")
	}
	passphrase, err := a.statePassphrase(ctx, passphrase)
	if err != nil {
		return err
	}
	acc, err := a.etcdRestoreAccess(ctx, passphrase)
	if err != nil {
		return err
	}
	//nolint:contextcheck // the run outlives the request that starts it
	return a.startIn(&a.job, sessionRunner(ticket), "etcd-restore", EtcdRestoreRequest{Snapshot: name}, func(ctx context.Context, j *Job) error {
		if err := a.stopEtcdSnapshot(ctx, j); err != nil {
			return err
		}
		j.Add("Restoring the management cluster's etcd from " + name)
		file, err := a.fetchEtcdSnapshot(ctx, acc.setup, acc.folder, name, passphrase)
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(file) }()
		j.Add("The snapshot matches its checksum")
		open := func() (io.ReadCloser, error) { return os.Open(file) } //nolint:gosec // the appliance's own file
		if err := a.Talos.Restore(ctx, acc.admin, acc.nodes, open, j.Add); err != nil {
			return fmt.Errorf("restoring etcd: %w", err)
		}
		j.Add("etcd is restored and runs on every control-plane node that answered")
		return nil
	})
}

type etcdRestoreAccess struct {
	setup  *backupSetup
	admin  []byte
	nodes  []string
	folder string
}

func (a *Appliance) etcdRestoreAccess(ctx context.Context, passphrase string) (*etcdRestoreAccess, error) {
	b, err := a.backupSetup()
	if err != nil {
		return nil, err
	}
	admin, err := a.stateCredential(ctx, passphrase, talosconfigName)
	if err != nil {
		return nil, err
	}
	nodes, err := provisioner.TalosEndpoints(admin)
	if err != nil {
		return nil, fmt.Errorf("the management cluster's talosconfig: %w", err)
	}
	return &etcdRestoreAccess{setup: b, admin: admin, nodes: nodes, folder: provisioner.ManagementEtcdFolder(b.target.Prefix)}, nil
}

func (a *Appliance) fetchEtcdSnapshot(ctx context.Context, b *backupSetup, folder, name, passphrase string) (string, error) {
	identity, err := b.snapshotIdentity(ctx, passphrase)
	if err != nil {
		return "", err
	}
	info, err := provisioner.ReadEtcdSnapshot(ctx, b.store, folder, name)
	if err != nil {
		return "", fmt.Errorf("snapshot %s: %w", name, err)
	}
	want := info.SHA256
	sealed, err := b.store.Get(ctx, folder+"/"+name)
	if err != nil {
		return "", fmt.Errorf("reading snapshot %s: %w", name, err)
	}
	defer func() { _ = sealed.Close() }()
	f, err := a.plainFile("etcd-restore-*.db")
	if err != nil {
		return "", fmt.Errorf("making room for the snapshot: %w", err)
	}
	sum, _, err := provisioner.DecryptEtcdSnapshot(sealed, identity.String(), f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && want != "" && sum != want {
		err = fmt.Errorf("snapshot %s does not match its checksum", name)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (b *backupSetup) snapshotIdentity(ctx context.Context, passphrase string) (*provisioner.AgeKey, error) {
	r, err := b.store.Get(ctx, provisioner.ManagementEtcdIdentity(b.target.Prefix))
	if err != nil {
		return nil, fmt.Errorf("reading the snapshots' key: %w", err)
	}
	defer func() { _ = r.Close() }()
	return openIdentity(r, passphrase)
}

const snapshotKeyName = "snapshot-key.age"

func (a *Appliance) SnapshotKey(ctx context.Context, passphrase string) ([]byte, error) {
	key, err := a.statePassphrase(ctx, passphrase)
	if err != nil {
		return nil, err
	}
	var identities []*provisioner.AgeKey
	target, err := a.targetIdentity(ctx, key)
	switch {
	case err == nil:
		identities = append(identities, target)
	case !errors.Is(err, ErrNoEtcdBackups):
		return nil, err
	}
	if keys := a.volumeBackupKeys(); keys != nil {
		sealed, err := base64.StdEncoding.DecodeString(keys.Sealed)
		if err != nil {
			return nil, fmt.Errorf("the volume snapshots' sealed key: %w", err)
		}
		volume, err := openIdentity(bytes.NewReader(sealed), key)
		if err != nil {
			return nil, err
		}
		identities = append(identities, volume)
	}
	if len(identities) == 0 {
		return nil, ErrNoEtcdBackups
	}
	var out strings.Builder
	for _, identity := range identities {
		out.WriteString(identity.String())
		out.WriteByte('\n')
	}
	return []byte(out.String()), nil
}

func (a *Appliance) targetIdentity(ctx context.Context, passphrase string) (*provisioner.AgeKey, error) {
	sealed, err := os.ReadFile(a.etcdBackupFile(snapshotKeyName))
	if err == nil {
		return openIdentity(bytes.NewReader(sealed), passphrase)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the snapshots' key: %w", err)
	}
	b, err := a.backupSetup()
	if err != nil {
		return nil, err
	}
	return b.snapshotIdentity(ctx, passphrase)
}

func (a *Appliance) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}
