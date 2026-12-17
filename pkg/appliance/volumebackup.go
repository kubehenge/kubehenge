package appliance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	volumeBackupEvery = DefaultEtcdBackupHours * time.Hour
	volumeBackupKeep  = DefaultEtcdBackupKeep
	ApplianceCopyCap  = 1 << 30
)

const volumeTalosconfig = "volume-talosconfig"

type volumeBackupKeys struct {
	Recipient  string    `json:"recipient"`
	Sealed     string    `json:"sealed"`
	Nodes      []string  `json:"nodes"`
	Since      time.Time `json:"since"`
	SharesHost bool      `json:"sharesHost,omitempty"`
}

const sharesHost = "kubehenge.dev/shares-host"

type VolumeBackupStatus struct {
	Claim      string                    `json:"claim"`
	Last       *provisioner.EtcdSnapshot `json:"last,omitempty"`
	Next       *time.Time                `json:"next,omitempty"`
	Error      string                    `json:"error,omitempty"`
	Failed     *time.Time                `json:"failed,omitempty"`
	Copy       *BackupCopy               `json:"copy,omitempty"`
	Export     *ExportRecord             `json:"export,omitempty"`
	SharesHost bool                      `json:"sharesHost,omitempty"`
}

type BackupCopy struct {
	Snapshot string `json:"snapshot,omitempty"`
	Bytes    int64  `json:"bytes"`
	Cap      int64  `json:"cap"`
	Error    string `json:"error,omitempty"`
}

type volumeBackupRecord struct {
	Last   *provisioner.EtcdSnapshot `json:"last,omitempty"`
	Error  string                    `json:"error,omitempty"`
	Failed *time.Time                `json:"failed,omitempty"`
	Copy   *BackupCopy               `json:"copy,omitempty"`
	Export *ExportRecord             `json:"export,omitempty"`
}

func (a *Appliance) applianceCopy() backupstore.Dir {
	return backupstore.Dir{Root: filepath.Join(a.Dir, "backup-copy")}
}

func volumeIdentityKey(recipient string) string {
	sum := sha256.Sum256([]byte(recipient))
	return path.Join("management", "identities", hex.EncodeToString(sum[:])+".age")
}

func (a *Appliance) setUpVolumeBackups(ctx context.Context, talos, admin []byte, passphrase string) error {
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	keys, err := readJSONFile[volumeBackupKeys](a.etcdBackupFile("volume.json"))
	if errors.Is(err, fs.ErrNotExist) {
		keys, err = newVolumeBackupKeys(passphrase, a.KeyWorkFactor)
		if keys != nil {
			keys.Since = a.now()
		}
	}
	if err != nil {
		return err
	}
	var nodes etcdBackupKeys
	talosconfig, err := a.etcdBackupCredential(ctx, talos, &nodes)
	if err != nil {
		return err
	}
	keys.Nodes = nodes.Nodes
	keys.SharesHost = a.volumeSharesHost(ctx, admin, keys.SharesHost)
	if err := os.MkdirAll(a.etcdBackupDir(), privateDir); err != nil {
		return fmt.Errorf("keeping the backups' settings: %w", err)
	}
	if err := WriteFileAtomic(a.etcdBackupFile(volumeTalosconfig), talosconfig); err != nil {
		return err
	}
	return writeJSONFile(a.etcdBackupFile("volume.json"), keys)
}

func (a *Appliance) renewVolumeBackupCredential(ctx context.Context, admin []byte) error {
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	keys, err := readJSONFile[volumeBackupKeys](a.etcdBackupFile("volume.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var nodes etcdBackupKeys
	talosconfig, err := a.etcdBackupCredential(ctx, admin, &nodes)
	if err != nil {
		return err
	}
	keys.Nodes = nodes.Nodes
	if err := WriteFileAtomic(a.etcdBackupFile(volumeTalosconfig), talosconfig); err != nil {
		return err
	}
	return writeJSONFile(a.etcdBackupFile("volume.json"), keys)
}

func (a *Appliance) volumeSharesHost(ctx context.Context, admin []byte, before bool) bool {
	kube, err := a.managementClient(admin)
	if err == nil {
		var d *appsv1.Deployment
		if d, err = kube.AppsV1().Deployments(backupstore.Namespace).Get(ctx, backupstore.Service, metav1.GetOptions{}); err == nil {
			return d.Annotations[sharesHost] == "true"
		}
	}
	if a.Log != nil {
		a.Log.Warn("reading whether the backup volume shares its host", "error", err)
	}
	return before
}

func newVolumeBackupKeys(passphrase string, workFactor int) (*volumeBackupKeys, error) {
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, fmt.Errorf("making the snapshots' key: %w", err)
	}
	sealed, err := sealIdentity(identity, passphrase, workFactor)
	if err != nil {
		return nil, err
	}
	return &volumeBackupKeys{Recipient: identity.Recipient().String(), Sealed: base64.StdEncoding.EncodeToString(sealed)}, nil
}

func (a *Appliance) volumeBackupKeys() *volumeBackupKeys {
	keys, _ := readJSONFile[volumeBackupKeys](a.etcdBackupFile("volume.json"))
	return keys
}

func (a *Appliance) volumeBackupRecord() *volumeBackupRecord {
	rec, _ := readJSONFile[volumeBackupRecord](a.etcdBackupFile("volume-status.json"))
	if rec == nil {
		rec = &volumeBackupRecord{}
	}
	return rec
}

func (a *Appliance) VolumeBackups() *VolumeBackupStatus {
	keys := a.volumeBackupKeys()
	if keys == nil {
		return nil
	}
	rec := a.volumeBackupRecord()
	st := &VolumeBackupStatus{
		Claim: backupstore.Namespace + "/" + backupstore.Claim,
		Last:  rec.Last, Error: rec.Error, Failed: rec.Failed, Copy: rec.Copy, Export: rec.Export,
		SharesHost: keys.SharesHost,
	}
	next := keys.Since
	if rec.Last != nil {
		next = rec.Last.Time.Add(volumeBackupEvery)
	}
	if rec.Failed != nil && (rec.Last == nil || rec.Failed.After(rec.Last.Time)) {
		next = later(next, rec.Failed.Add(etcdBackupRetry))
	}
	st.Next = &next
	return st
}

func (a *Appliance) volumeBackupDue(now time.Time) bool {
	st := a.VolumeBackups()
	return st != nil && !now.Before(*st.Next)
}

func (a *Appliance) openVolume(ctx context.Context) (provisioner.ObjectStore, error) { //nolint:ireturn // tests stand in for the store
	if a.OpenVolume != nil {
		return a.OpenVolume(ctx)
	}
	api, err := a.interfaceAPI()
	if err != nil {
		return nil, err
	}
	if err = a.wakeStore(ctx, api.kube); err != nil {
		return nil, err
	}
	secret, err := api.kube.CoreV1().Secrets(backupstore.Namespace).Get(ctx, backupstore.TokenSecret, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the backup volume's token: %w", err)
	}
	return &backupstore.Client{Base: backupstore.ForwardBase, Token: string(secret.Data[backupstore.TokenKey]), HTTP: api.store.HTTPClient()}, nil
}

type interfaceAPI struct {
	kube  kubernetes.Interface
	store *backupstore.Forward
}

func (a *Appliance) interfaceAPI() (*interfaceAPI, error) {
	raw, err := os.ReadFile(a.KubeconfigPath())
	if err != nil {
		return nil, fmt.Errorf("the interface's kubeconfig: %w", err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("the interface's kubeconfig: %w", err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("a client for the management cluster: %w", err)
	}
	return &interfaceAPI{kube: kube, store: backupstore.NewForward(cfg, kube)}, nil
}

func (a *Appliance) SnapshotVolume() (provisioner.BackupVolume, error) { //nolint:ireturn // the controller's and the interface's volume are one interface
	api, err := a.interfaceAPI()
	if err != nil {
		return nil, err
	}
	v := a.storeVolume(api.kube)
	v.HTTP, v.Base, v.Life = api.store.HTTPClient(), backupstore.ForwardBase, backupstore.LookLife
	return v, nil
}

func (a *Appliance) storeVolume(kube kubernetes.Interface) *backupstore.Volume {
	return &backupstore.Volume{Kube: kube, Annotation: backupstore.InterfaceWakeAnnotation, VMs: a.readVMHosts, Log: a.Log, Now: a.Now}
}

const applianceHolder = "the appliance's backups"

var storeReadyPoll = 2 * time.Second

func (a *Appliance) wakeStore(ctx context.Context, kube kubernetes.Interface) error {
	v := a.storeVolume(kube)
	for {
		err := v.Wake(ctx, applianceHolder)
		if !errors.Is(err, provisioner.ErrVolumeAsleep) {
			return err //nolint:wrapcheck // Wake says what failed
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the backup volume's store did not start: %w", ctx.Err())
		case <-time.After(storeReadyPoll):
		}
	}
}

func (a *Appliance) sleepVolume(ctx context.Context) error {
	if a.OpenVolume != nil {
		return nil
	}
	kube, err := a.interfaceClient()
	if err != nil {
		return err
	}
	return a.storeVolume(kube).Done(ctx, applianceHolder) //nolint:wrapcheck // Done says what failed
}

func (a *Appliance) storeOnVolume(ctx context.Context, keys *volumeBackupKeys, file string, taken *provisioner.EtcdSnapshot) (storedSnapshot, error) {
	snap := *taken
	to, err := age.ParseHybridRecipient(keys.Recipient)
	if err != nil {
		return storedSnapshot{}, fmt.Errorf("the snapshots' key: %w", err)
	}
	store, err := a.openVolume(ctx)
	if err != nil {
		return storedSnapshot{}, err
	}
	key := volumeIdentityKey(keys.Recipient)
	if _, err = store.Stat(ctx, key); errors.Is(err, provisioner.ErrNoObject) {
		sealed, derr := base64.StdEncoding.DecodeString(keys.Sealed)
		if derr != nil {
			return storedSnapshot{}, fmt.Errorf("the snapshots' sealed key: %w", derr)
		}
		if _, err = store.Put(ctx, key, bytes.NewReader(sealed), nil); err != nil {
			return storedSnapshot{}, fmt.Errorf("storing the snapshots' key: %w", err)
		}
	} else if err != nil {
		return storedSnapshot{}, fmt.Errorf("the backup volume: %w", err)
	}
	folder := provisioner.ManagementEtcdFolder("")
	if err = storeFile(ctx, store, folder, &snap, file, to); err != nil {
		return storedSnapshot{}, fmt.Errorf("storing the snapshot on the backup volume: %w", err)
	}
	var pruneErr error
	if _, err = provisioner.PruneEtcdSnapshots(ctx, store, folder, volumeBackupKeep, a.now()); err != nil {
		pruneErr = fmt.Errorf("deleting older snapshots on the backup volume: %w", err)
	}
	return storedSnapshot{&snap, pruneErr}, nil
}

func storeFile(ctx context.Context, store provisioner.ObjectStore, folder string, taken *provisioner.EtcdSnapshot, file string, to age.Recipient) error {
	f, err := os.Open(file) //nolint:gosec // the appliance's own file
	if err != nil {
		return fmt.Errorf("reading the snapshot: %w", err)
	}
	defer func() { _ = f.Close() }()
	return provisioner.StoreEtcdSnapshot(ctx, store, folder, taken, f, to) //nolint:wrapcheck // the caller names the store
}

const copyOwnerKey = "management/cluster"

const maxRecipient = 4096

var ErrForeignCopy = errors.New("the appliance's copy holds the backups of a management cluster removed since, not of this one. It is not restored onto this cluster")

func (a *Appliance) checkCopyOwner(ctx context.Context, recipient string) error {
	r, err := a.applianceCopy().Get(ctx, copyOwnerKey)
	if err != nil {
		if errors.Is(err, provisioner.ErrNoObject) || errors.Is(err, fs.ErrNotExist) {
			return ErrForeignCopy
		}
		return fmt.Errorf("the appliance's copy: %w", err)
	}
	defer func() { _ = r.Close() }()
	owner, err := io.ReadAll(io.LimitReader(r, maxRecipient))
	if err != nil {
		return fmt.Errorf("the appliance's copy: %w", err)
	}
	if string(owner) != recipient {
		return ErrForeignCopy
	}
	return nil
}

func (a *Appliance) copyCap() int64 {
	if a.CopyCap > 0 {
		return a.CopyCap
	}
	return ApplianceCopyCap
}

func (a *Appliance) copyOnAppliance(ctx context.Context, keys *volumeBackupKeys, file string, taken *provisioner.EtcdSnapshot, export []byte, prev *BackupCopy) *BackupCopy {
	c := &BackupCopy{Cap: a.copyCap()}
	err := a.replaceCopy(ctx, keys, file, taken, export, c.Cap)
	switch {
	case err == nil:
		c.Snapshot = taken.Name
	case prev != nil:
		c.Snapshot = prev.Snapshot
	}
	c.Bytes, _ = a.applianceCopy().Size(ctx)
	if err != nil {
		c.Error = err.Error()
	}
	return c
}

const (
	copyStaging  = ".new"
	copyReplaced = ".old"
)

func (a *Appliance) replaceCopy(ctx context.Context, keys *volumeBackupKeys, file string, taken *provisioner.EtcdSnapshot, export []byte, capBytes int64) error {
	snap := *taken
	to, err := age.ParseHybridRecipient(keys.Recipient)
	if err != nil {
		return fmt.Errorf("the snapshots' key: %w", err)
	}
	sealed, err := base64.StdEncoding.DecodeString(keys.Sealed)
	if err != nil {
		return fmt.Errorf("the snapshots' sealed key: %w", err)
	}
	live := a.applianceCopy().Root
	staged := backupstore.Dir{Root: live + copyStaging}
	if err = os.RemoveAll(staged.Root); err != nil {
		return fmt.Errorf("clearing room for the appliance's copy: %w", err)
	}
	defer func() { _ = os.RemoveAll(staged.Root) }()
	err = storeFile(ctx, staged, provisioner.ManagementEtcdFolder(""), &snap, file, to)
	if err == nil {
		_, err = staged.Put(ctx, volumeIdentityKey(keys.Recipient), bytes.NewReader(sealed), nil)
	}
	if err == nil {
		_, err = staged.Put(ctx, copyOwnerKey, strings.NewReader(keys.Recipient), nil)
	}
	if err == nil && export != nil {
		_, err = staged.Put(ctx, exportKey(taken.Name), bytes.NewReader(export), nil)
	}
	if err != nil {
		return fmt.Errorf("the appliance's copy: %w", err)
	}
	size, err := staged.Size(ctx)
	if err != nil {
		return fmt.Errorf("the appliance's copy: %w", err)
	}
	if size > capBytes {
		return fmt.Errorf("the appliance's copy of snapshot %s with its export would take %s, more than its cap of %s. The backup volume keeps it alone, and the appliance keeps its last copy that fit", taken.Name, mebibytes(size), mebibytes(capBytes))
	}
	old := live + copyReplaced
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("the appliance's copy: %w", err)
	}
	if err := os.Rename(live, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the appliance's copy: %w", err)
	}
	if err := os.Rename(staged.Root, live); err != nil {
		_ = os.Rename(old, live)
		return fmt.Errorf("the appliance's copy: %w", err)
	}
	_ = os.RemoveAll(old)
	return nil
}

func (a *Appliance) sweepCopy() error {
	live := a.applianceCopy().Root
	if _, err := os.Stat(live); errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(live+copyReplaced, live); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("restoring the appliance's copy: %w", err)
		}
	}
	return errors.Join(os.RemoveAll(live+copyStaging), os.RemoveAll(live+copyReplaced))
}

func mebibytes(n int64) string {
	if n < mib {
		return fmt.Sprintf("%d bytes", n)
	}
	return fmt.Sprintf("%d MiB", (n+mib-1)/mib)
}

func (a *Appliance) CleanUp() error {
	return errors.Join(a.sweepCopy(), os.RemoveAll(a.plainDir()))
}

func (a *Appliance) plainDir() string {
	return filepath.Join(a.Dir, "plain")
}

func (a *Appliance) plainFile(pattern string) (*os.File, error) {
	if err := os.MkdirAll(a.plainDir(), privateDir); err != nil {
		return nil, err //nolint:wrapcheck // the caller says what it made room for
	}
	return os.CreateTemp(a.plainDir(), pattern) //nolint:wrapcheck // the caller says what it made room for
}

func (a *Appliance) snapshotToFile(ctx context.Context, credential string, nodes []string) (string, error) {
	talosconfig, err := os.ReadFile(a.etcdBackupFile(credential))
	if err != nil {
		return "", fmt.Errorf("the snapshots' talosconfig: %w", err)
	}
	stream, err := a.Talos.Snapshot(ctx, talosconfig, nodes)
	if err != nil {
		return "", fmt.Errorf("reaching etcd: %w", err)
	}
	defer func() { _ = stream.Close() }()
	f, err := a.plainFile("etcd-snapshot-*.db")
	if err != nil {
		return "", fmt.Errorf("making room for the snapshot: %w", err)
	}
	_, err = io.Copy(f, &ctxReader{ctx: ctx, r: stream})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("reading the snapshot from etcd: %w", err)
	}
	return f.Name(), nil
}

type ctxReader struct {
	ctx context.Context //nolint:containedctx // bounds one copy
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err //nolint:wrapcheck // the context's own
	}
	return c.r.Read(p) //nolint:wrapcheck // io.Reader's own errors, io.EOF among them
}

func (a *Appliance) backUpToVolume(ctx context.Context, keys *volumeBackupKeys, file string, taken *provisioner.EtcdSnapshot) (*provisioner.EtcdSnapshot, error) {
	stored, err := a.storeOnVolume(ctx, keys, file, taken)
	rec := a.volumeBackupRecord()
	export, exportErr := a.exportToVolume(ctx, keys, taken.Name)
	err = errors.Join(err, a.sleepVolume(ctx))
	if exportErr == nil {
		rec.Export = export.record
	}
	if c := a.copyOnAppliance(ctx, keys, file, taken, export.sealed, rec.Copy); c.Error == "" || !snapshotStopped(ctx) {
		rec.Copy = c
	}
	err = errors.Join(err, exportErr)
	switch {
	case err == nil:
		rec.Last, rec.Error, rec.Failed = stored.snap, pruneWarning(errors.Join(stored.pruneErr, export.pruneErr)), nil
	case !snapshotStopped(ctx):
		now := a.now()
		rec.Error, rec.Failed = err.Error(), &now
	}
	if werr := writeJSONFile(a.etcdBackupFile("volume-status.json"), rec); werr != nil {
		err = errors.Join(err, werr)
	}
	return stored.snap, err
}

type BackupSummary struct {
	Where    []string   `json:"where"`
	Last     *time.Time `json:"last,omitempty"`
	Error    string     `json:"error,omitempty"`
	SameHost bool       `json:"sameHost,omitempty"`
}

func (st *EtcdBackupStatus) Summary() *BackupSummary {
	s := &BackupSummary{}
	var errs []string
	newer := func(t time.Time) {
		if s.Last == nil || t.After(*s.Last) {
			s.Last = &t
		}
	}
	if v := st.Volume; v != nil {
		s.Where = append(s.Where, "backup volume "+v.Claim)
		if v.Copy != nil && v.Copy.Snapshot != "" {
			s.Where = append(s.Where, "appliance copy")
		}
		if v.Last != nil {
			newer(v.Last.Time)
		}
		if v.Error != "" {
			errs = append(errs, "backup volume: "+v.Error)
		}
		if v.Copy != nil && v.Copy.Error != "" {
			errs = append(errs, "appliance copy: "+v.Copy.Error)
		}
	}
	if st.Settings != nil {
		s.Where = append(s.Where, "target "+st.Settings.Target)
		if st.Last != nil {
			newer(st.Last.Time)
		}
		if st.Error != "" {
			errs = append(errs, "target "+st.Settings.Target+": "+st.Error)
		}
	}
	s.Error = strings.Join(errs, "; ")
	s.SameHost = st.Volume != nil && st.Volume.SharesHost && st.Settings == nil
	return s
}

const copyNearCap = 80

const copyRoom = 2

func (a *Appliance) CopyTight(free uint64) *BackupCopy {
	st := a.VolumeBackups()
	if st == nil || st.Copy == nil {
		return nil
	}
	c := *st.Copy
	c.Cap = a.copyCap()
	if c.Bytes*100 >= c.Cap*copyNearCap || free < uint64(copyRoom*c.Bytes) { //nolint:gosec // a size is never negative
		return &c
	}
	return nil
}

const moduleAddress = "module.management."

const backupVolumeAddress = moduleAddress + "proxmox_virtual_environment_vm.backups"

func (a *Appliance) liftBackupVolume(ctx context.Context, j *Job, env []string) error {
	held, err := a.backupVolumeHeld(ctx, j, env)
	if err != nil || !held {
		return err
	}
	j.Add("Lifting the backup volume's protection, so that it is removed too")
	return a.tofu(ctx, j, env, jsonMessage, "apply", "-auto-approve", "-input=false", "-json",
		"-target="+backupVolumeAddress, "-var=backup_volume_protection=false")
}

func (a *Appliance) keepBackupVolume(ctx context.Context, j *Job, env []string) error {
	held, err := a.backupVolumeHeld(ctx, j, env)
	if err != nil || !held {
		return err
	}
	j.Add("Keeping the backup volume and its VM " + backupVolumeAddress + " on Proxmox VE")
	return a.tofu(ctx, j, env, plainLine, "state", "rm", backupVolumeAddress)
}

func (a *Appliance) backupVolumeHeld(ctx context.Context, j *Job, env []string) (bool, error) {
	held := false
	// OpenTofu fails on an address the state does not hold, so the whole list is read.
	err := a.tofu(ctx, j, env, func(line string) string {
		held = held || strings.TrimSpace(line) == backupVolumeAddress
		return ""
	}, "state", "list")
	return held, err
}

func (a *Appliance) volumeBackupFailed(err error) {
	rec := a.volumeBackupRecord()
	now := a.now()
	rec.Error, rec.Failed = err.Error(), &now
	if werr := writeJSONFile(a.etcdBackupFile("volume-status.json"), rec); werr != nil && a.Log != nil {
		a.Log.Error("recording a failed backup", "error", werr)
	}
}
