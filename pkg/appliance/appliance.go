// Package appliance is what Kubehenge's appliance keeps and runs beside the interface.
package appliance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/kubehenge/kubehenge/pkg/atomicfile"
	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	privateDir       = 0o700
	privateFile      = 0o600
	publicDir        = 0o755
	publicFile       = 0o644
	publicExecutable = 0o755
	anyExecute       = 0o111
)

type Appliance struct {
	Dir                 string
	KeyDir              string
	Module              string
	Tofu                string
	ProxmoxURL          string
	ProxmoxCA           string
	ProxmoxCAFile       string
	ProxmoxInsecure     bool
	HostTimeServers     []string
	HostProxy           string
	Release             string
	Log                 *slog.Logger
	InterfaceKubeconfig func(ctx context.Context, admin []byte, endpoint, tokenFile string) ([]byte, error)
	ManagementClient    func(admin []byte) (kubernetes.Interface, error)
	NextID              func(ctx context.Context, t *pve.Ticket) (pve.NextID, error)
	Reads               NodeReads
	Talos               TalosAccess
	OpenStore           provisioner.OpenStore
	TargetKey           func(ctx context.Context, target string) (StoredTargetKey, error)
	SiteChains          SiteChains
	TalosLogs           provisioner.TalosLogDialer
	sitePublic          *x509.CertPool
	OpenVolume          func(ctx context.Context) (provisioner.ObjectStore, error)
	ExportObjects       func(ctx context.Context) ([]byte, error)
	ManagementEtcd      func(ctx context.Context) (set provisioner.EtcdSet, found bool, err error)
	FreeSpace           func(path string) (uint64, error)
	CopyCap             int64
	waitVolume          time.Duration
	stallPause          time.Duration
	etcdPoll            time.Duration
	certificatePoll     time.Duration
	vmHosts             backupstore.VMReader
	protect             func(ctx context.Context, t *pve.Ticket, vm managementVM, value protection) error
	dial                func(ctx context.Context, network, address string) (net.Conn, error)
	neighbours          func(address netip.Addr) neighbour
	vmStatus            func(ctx context.Context, t *pve.Ticket) map[string]string
	Now                 func() time.Time
	KeyWorkFactor       int
	Addresses           func() (map[string][]string, error)

	HeadlampDir string

	headlampMu     sync.Mutex
	headlampDirect []string

	mu             sync.Mutex
	specMu         sync.Mutex
	keyMu          sync.Mutex
	keysMu         sync.Mutex
	etcdRenewTried time.Time
	siteFault      string
	job            *Job
	templateJob    *Job
	locationJob    *Job
	snapshot       *snapshotRun
	stopping       bool
}

var ErrPassphrase = errors.New("the passphrase does not open the management cluster's state")

var errAlreadyDestroyed = errors.New("the management cluster is destroyed already")

var ErrRemovalUnfinished = errors.New("a removal of the management cluster did not finish. Remove it again to finish it, before applying again")

func (a *Appliance) KubeconfigPath() string { return filepath.Join(a.Dir, "interface.kubeconfig") }

func (a *Appliance) Ready() bool {
	_, err := os.Stat(a.KubeconfigPath())
	return err == nil
}

func (a *Appliance) HasState() bool {
	_, err := os.Stat(filepath.Join(a.workdir(), "terraform.tfstate"))
	return err == nil
}

func (a *Appliance) SavedSettings() *Settings {
	raw, err := os.ReadFile(filepath.Join(a.workdir(), "settings.json"))
	if err != nil {
		return nil
	}
	var s Settings
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	if s.ControllerImageRelease != a.Release {
		s.ControllerImage, s.ControllerImageRelease = "", ""
	}
	return &s
}

func (a *Appliance) SettingsStamp() string {
	raw, err := os.ReadFile(filepath.Join(a.workdir(), "settings.json"))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func (a *Appliance) Current() *JobView {
	a.mu.Lock()
	j := a.job
	a.mu.Unlock()
	return j.view()
}

func (a *Appliance) WholeLog() []string {
	a.mu.Lock()
	j := a.job
	a.mu.Unlock()
	if j == nil {
		return nil
	}
	return j.Log()
}

func (a *Appliance) RanAt(at time.Time) bool {
	a.mu.Lock()
	j := a.job
	a.mu.Unlock()
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if at.Before(j.Started.Add(-time.Minute)) {
		return false
	}
	if j.Finished.IsZero() {
		return j.State == StateRunning
	}
	return at.Before(j.Finished.Add(time.Minute))
}

func (a *Appliance) Apply(settings *Settings, placed []string, passphrase string, ticket *pve.Ticket, ready func(ctx context.Context, kubeconfig []byte) error) error {
	return a.ApplyFrom("", settings, placed, passphrase, ticket, ready)
}

func (a *Appliance) ApplyFrom(stamp string, settings *Settings, placed []string, passphrase string, ticket *pve.Ticket, ready func(ctx context.Context, kubeconfig []byte) error) error {
	if a.removalUnfinished() {
		return ErrRemovalUnfinished
	}
	s := *settings
	was := a.SavedSettings()
	if err := s.ValidateAgainst(was); err != nil {
		return err
	}
	if was != nil && a.Ready() {
		if err := s.KeepsFixed(was, placed); err != nil {
			return err
		}
	}
	passphrase, err := a.statePassphrase(context.Background(), passphrase)
	if err != nil {
		return err
	}
	roots, rootsErr := x509.SystemCertPool()
	if rootsErr != nil {
		roots = x509.NewCertPool()
	}
	silent := s.markPublicIssuers(context.Background(), roots, a.ProxmoxURL, was)
	checking, cancel := context.WithTimeout(context.Background(), siteCheckTimeout)
	unchecked, kept, err := a.resolveSiteKeeping(checking, &s)
	cancel()
	if err != nil {
		return err
	}
	same := func() error {
		if stamp != "" && stamp != a.SettingsStamp() {
			return ErrSettingsChanged
		}
		return nil
	}
	return a.startChecked(&a.job, sessionRunner(ticket), "apply", nil, same, func(ctx context.Context, j *Job) error {
		noteSite(j, &s, unchecked, kept)
		if len(silent) > 0 {
			j.Add("Kept the saved public-issuer check of " + strings.Join(silent, ", ") + ". They did not answer.")
		}
		kubeconfig, err := a.run(ctx, j, &s, passphrase, ticket)
		if err != nil {
			return err
		}
		if err := ready(ctx, kubeconfig); err != nil {
			return fmt.Errorf("the management cluster is up, but the interface cannot use it: %w", err)
		}
		return nil
	})
}

func (a *Appliance) Check(settings *Settings, placed []string) error {
	was := a.SavedSettings()
	if err := settings.ValidateAgainst(was); err != nil {
		return err
	}
	if was != nil && a.Ready() {
		return settings.KeepsFixed(was, placed)
	}
	return nil
}

func (a *Appliance) ReleasesHA(next *Settings) bool {
	if next.ProxmoxHA {
		return false
	}
	if was := a.SavedSettings(); was != nil && was.ProxmoxHA {
		return true
	}
	_, err := os.Stat(a.haReleasePath())
	return err == nil
}

func (a *Appliance) HAReleased() error {
	if err := os.Remove(a.haReleasePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("recording that Proxmox VE HA is off: %w", err)
	}
	return nil
}

func (a *Appliance) UpgradesPending() bool {
	_, err := os.Stat(a.upgradesPendingPath())
	return err == nil
}

func (a *Appliance) UpgradesSettled() error {
	if err := os.Remove(a.upgradesPendingPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("recording that the run's follow-up is done: %w", err)
	}
	return nil
}

func (a *Appliance) BuildTemplate(ticket *pve.Ticket, request any, run func(ctx context.Context, j *Job) error) error {
	return a.startIn(&a.templateJob, sessionRunner(ticket), "template", request, run)
}

func (a *Appliance) TemplateJob() *JobView {
	a.mu.Lock()
	j := a.templateJob
	a.mu.Unlock()
	return j.view()
}

// StartLocation runs a change to a further Proxmox VE, one run at a time with the others.
func (a *Appliance) StartLocation(ticket *pve.Ticket, request any, run func(ctx context.Context, j *Job) error) error {
	return a.startIn(&a.locationJob, sessionRunner(ticket), "location", request, run)
}

func (a *Appliance) LocationJob() *JobView {
	a.mu.Lock()
	j := a.locationJob
	a.mu.Unlock()
	return j.view()
}

func (a *Appliance) Busy() bool { return a.Idle() != nil }

func (a *Appliance) Holding() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopping {
		return "Appliance stopping"
	}
	if a.running() == nil {
		unlock, err := tryLock(a.Dir)
		if errors.Is(err, errLocked) {
			return "Appliance upgrade finishing its checks"
		}
		if err == nil {
			unlock()
		}
	}
	return ""
}

func (a *Appliance) Idle() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running()
}

type BackupsOnRemove int

const (
	KeepBackups BackupsOnRemove = iota
	DeleteBackups
)

func (a *Appliance) Remove(passphrase string, backups BackupsOnRemove, ticket *pve.Ticket, before func(ctx context.Context, j *Job) error, gone func(context.Context, *Job)) error {
	if _, err := os.Stat(filepath.Join(a.workdir(), "terraform.tfstate")); err != nil {
		return errors.New("there is no management cluster to remove")
	}
	passphrase, err := a.statePassphrase(context.Background(), passphrase)
	if err != nil {
		return err
	}
	release, forget := a.keepBackupVolume, a.forgetRemoved
	if backups == DeleteBackups {
		release, forget = a.liftBackupVolume, a.forgetRemovedWithCopy
	}
	return a.start(ticket, "remove", func(ctx context.Context, j *Job) error {
		env, err := a.removalEnv(ctx, j, passphrase, ticket)
		if errors.Is(err, errAlreadyDestroyed) {
			return clearDestroyed(ctx, j, forget, gone)
		}
		if err != nil {
			return err
		}
		if err := before(ctx, j); err != nil {
			return err
		}
		if err := a.init(ctx, j, env); err != nil {
			return err
		}
		if err := a.stopBackupStore(ctx, j, env, ticket); err != nil {
			return err
		}
		if err := a.releaseBackupVolume(ctx, j, env, release); err != nil {
			return err
		}
		j.Add("Destroying the management cluster")
		if err := a.applyPlanned(ctx, j, env, ticket, nil, "-destroy"); err != nil {
			return err
		}
		if err := forget(); err != nil {
			return err
		}
		gone(ctx, j)
		return nil
	})
}

const talosconfigName = "talosconfig"

func (a *Appliance) Credential(ctx context.Context, passphrase, name string) ([]byte, error) {
	key, err := a.statePassphrase(ctx, passphrase)
	if err != nil {
		return nil, err
	}
	if name == talosconfigName && !a.Ready() {
		if talosconfig, found, err := a.keptTalosconfig(key); found {
			return talosconfig, err
		}
	}
	return a.stateCredential(ctx, key, name)
}

func (a *Appliance) CheckPassphrase(ctx context.Context, passphrase string) error {
	key, err := a.statePassphrase(ctx, passphrase)
	if err != nil {
		return err
	}
	if err = a.stateReadable(key); err != nil {
		return err
	}
	_, err = a.openState(ctx, a.stateEnv(key))
	return err
}

const errCutOff = "the appliance stopped during the run"

func (v *JobView) CutOff() bool {
	return v.State == StateFailed && (v.Error == errCutOff || strings.Contains(v.Error, ErrServiceStopped.Error()))
}

func (a *Appliance) LoadLast() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, slot := range []**Job{&a.job, &a.templateJob, &a.locationJob} {
		raw, err := os.ReadFile(a.recordFile(slot))
		if err != nil {
			continue
		}
		var v JobView
		if json.Unmarshal(raw, &v) != nil {
			continue
		}
		if v.State == StateRunning {
			v.State, v.Error = StateFailed, errCutOff
		}
		*slot = &Job{User: v.User, Automatic: v.Automatic, Kind: v.Kind, Started: v.Started, Finished: v.Finished, State: v.State, Error: v.Error, Stale: v.Stale, Request: v.Request, LeftBehind: v.LeftBehind, log: v.Log}
	}
}

func (a *Appliance) Stop(ctx context.Context) error {
	a.mu.Lock()
	a.stopping = true
	var running []*Job
	for _, j := range []*Job{a.job, a.templateJob, a.locationJob} {
		if j.running() && j.stop != nil {
			j.stop(ErrServiceStopped)
			running = append(running, j)
		}
	}
	a.mu.Unlock()
	for _, j := range running {
		a.Log.Info("waiting for the run under way to end", "kind", j.Kind)
		select {
		case <-j.done:
		case <-ctx.Done():
			return fmt.Errorf("waiting for the %s run to end: %w", j.Kind, ctx.Err())
		}
	}
	return nil
}

func (a *Appliance) Cancel(user string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	j := a.job
	if !j.running() || j.stop == nil {
		return ErrNothingRunning
	}
	j.mu.Lock()
	again := j.cancelled
	j.cancelled = true
	j.mu.Unlock()
	if again {
		return nil
	}
	j.Add("Cancelled by " + user + ". OpenTofu finishes its calls under way and saves its state")
	j.stop(ErrCancelled)
	return nil
}

func (a *Appliance) openState(ctx context.Context, env []string) (bool, error) {
	held, err := a.read(ctx, env, "state", "list")
	if err == nil {
		return len(bytes.TrimSpace(held)) == 0, nil
	}
	if fault := a.stateFileFault(); fault != nil {
		return false, fault
	}
	return false, ErrPassphrase
}

func (a *Appliance) removingPath() string { return filepath.Join(a.workdir(), "removing") }

func (a *Appliance) removalUnfinished() bool {
	_, err := os.Stat(a.removingPath())
	return err == nil
}

func clearDestroyed(ctx context.Context, j *Job, forget func() error, gone func(context.Context, *Job)) error {
	j.Add("The management cluster is destroyed already. Clearing what is left of it")
	if err := forget(); err != nil {
		return err
	}
	gone(ctx, j)
	return nil
}

func (a *Appliance) releaseBackupVolume(ctx context.Context, j *Job, env []string, release func(context.Context, *Job, []string) error) error {
	if err := WriteFileAtomic(a.removingPath(), nil); err != nil {
		return fmt.Errorf("marking the removal as under way: %w", err)
	}
	return release(ctx, j, env)
}

func (a *Appliance) removalEnv(ctx context.Context, j *Job, passphrase string, ticket *pve.Ticket) ([]string, error) {
	env, err := a.env(passphrase, ticketAuth(ticket))
	if err != nil {
		return nil, err
	}
	empty, err := a.openState(ctx, env)
	if err != nil {
		return nil, err
	}
	if empty {
		return nil, errAlreadyDestroyed
	}
	if err := a.checkLease(ctx, env); err != nil {
		return nil, err
	}
	return env, a.stopEtcdSnapshot(ctx, j)
}

func (a *Appliance) forgetRemoved() error {
	for _, name := range []string{
		a.KubeconfigPath(), a.TokenPath(), filepath.Join(a.workdir(), "terraform.tfstate.backup"), a.appliedPath(), a.etcdStartsPath(), a.talosconfigCopyPath(),
		a.etcdBackupFile("volume.json"), a.etcdBackupFile("volume-status.json"), a.etcdBackupFile(volumeTalosconfig), a.etcdBackupFile(snapshotKeyName),
		a.removingPath(), a.remakingPath(), filepath.Join(a.workdir(), "terraform.tfstate"),
	} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("clearing the removed cluster's state: %w", err)
		}
	}
	return a.StopEtcdBackups()
}

func (a *Appliance) forgetRemovedWithCopy() error {
	if err := os.RemoveAll(a.applianceCopy().Root); err != nil {
		return fmt.Errorf("deleting the appliance's copy of the backups: %w", err)
	}
	return a.forgetRemoved()
}

func (a *Appliance) stateReadable(key string) error {
	if err := ValidPassphrase(key); err != nil {
		return err
	}
	a.mu.Lock()
	running := a.job.running()
	a.mu.Unlock()
	if running {
		return ErrBusy
	}
	if _, err := os.Stat(a.statePath()); err != nil {
		return fmt.Errorf("there is no management cluster state yet: %s is missing", a.statePath())
	}
	return a.stateFileFault()
}

func (a *Appliance) stateOutput(ctx context.Context, key, name string) (string, error) {
	if err := a.stateReadable(key); err != nil {
		return "", err
	}
	out, err := a.output(ctx, a.stateEnv(key), name)
	if err != nil {
		return "", ErrPassphrase
	}
	return out, nil
}

func (a *Appliance) statePath() string { return filepath.Join(a.workdir(), "terraform.tfstate") }

func (a *Appliance) stateFileFault() error {
	file := a.statePath()
	raw, err := os.ReadFile(file) //nolint:gosec // the appliance's own state file
	if err != nil || json.Valid(raw) {
		return nil //nolint:nilerr // an unreadable file is OpenTofu's to report
	}
	what := "does not parse"
	if len(bytes.TrimSpace(raw)) == 0 {
		what = "is empty"
	}
	msg := fmt.Sprintf("the state file %s %s, as after a full disk or a damaged copy, so the passphrase is not the problem", file, what)
	if backup, berr := os.ReadFile(file + ".backup"); berr == nil && json.Valid(backup) { //nolint:gosec // OpenTofu's copy beside the state file
		msg += fmt.Sprintf(". The copy OpenTofu keeps parses. Put it back with: cp %s.backup %s", file, file)
	}
	return errors.New(msg)
}

func (a *Appliance) workdir() string { return filepath.Join(a.Dir, "management") }

func (a *Appliance) haReleasePath() string { return filepath.Join(a.workdir(), "ha-release") }

func (a *Appliance) upgradesPendingPath() string {
	return filepath.Join(a.workdir(), "upgrades-pending")
}

func (a *Appliance) running() error {
	switch {
	case a.stopping:
		return ErrStopping
	case a.job.running(), a.locationJob.running():
		return ErrBusy
	case a.templateJob.running():
		return ErrTemplateBusy
	}
	return nil
}

func (a *Appliance) start(ticket *pve.Ticket, what string, run func(ctx context.Context, j *Job) error) error {
	return a.startIn(&a.job, sessionRunner(ticket), what, nil, run)
}

type runner struct {
	user      string
	automatic bool
	until     time.Time
}

func sessionRunner(t *pve.Ticket) runner {
	return runner{user: t.Username, until: t.Issued.Add(pve.TicketLifetime)}
}

func (a *Appliance) startIn(slot **Job, by runner, what string, request any, run func(ctx context.Context, j *Job) error) error {
	return a.startChecked(slot, by, what, request, nil, run)
}

func (a *Appliance) startChecked(slot **Job, by runner, what string, request any, before func() error, run func(ctx context.Context, j *Job) error) error {
	var asked json.RawMessage
	if request != nil {
		raw, err := json.Marshal(request)
		if err != nil {
			return fmt.Errorf("recording what the run was asked: %w", err)
		}
		asked = raw
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.running(); err != nil {
		return err
	}
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	unlock, err := tryLock(a.Dir)
	switch {
	case errors.Is(err, errLocked):
		return ErrUpgrading
	case err != nil:
		return err
	}
	j := &Job{User: by.user, Automatic: by.automatic, Kind: what, Started: time.Now(), State: StateRunning, Request: asked, done: make(chan struct{})}
	*slot = j
	a.saveLog(slot, &JobView{User: j.User, Automatic: j.Automatic, Kind: what, Started: j.Started, State: StateRunning, Request: asked, Log: []string{}})
	ctx, cancel := context.WithDeadline(context.Background(), by.until)
	ctx, j.stop = context.WithCancelCause(ctx)
	go func() {
		defer close(j.done)
		defer cancel()
		defer j.stop(nil)
		err := run(ctx, j)
		if err != nil && !errors.Is(err, ErrCancelled) && errors.Is(context.Cause(ctx), ErrCancelled) {
			err = fmt.Errorf("%w, so run it again: %w", ErrCancelled, err)
		}
		state, errText := StateSucceeded, ""
		if err != nil {
			state, errText = StateFailed, err.Error()
		}
		var stale *StaleStateError
		errors.As(err, &stale)
		a.saveLog(slot, &JobView{User: j.User, Automatic: j.Automatic, Kind: what, Started: j.Started, Finished: time.Now(), State: state, Error: errText, Stale: stale, Request: j.Request, LeftBehind: j.left(), Log: j.Log()})
		unlock()
		j.mu.Lock()
		j.Finished, j.State, j.Error, j.Stale = time.Now(), state, errText, stale
		j.mu.Unlock()
		if err != nil {
			a.Log.Error(what+" failed", "user", j.User, "error", err)
			return
		}
		a.Log.Info(what+" succeeded", "user", j.User)
	}()
	return nil
}

func (a *Appliance) recordFile(slot **Job) string {
	switch slot {
	case &a.templateJob:
		return filepath.Join(a.Dir, "last-template.json")
	case &a.locationJob:
		return filepath.Join(a.Dir, "last-location.json")
	}
	return filepath.Join(a.workdir(), "last-apply.json")
}

func (a *Appliance) saveLog(slot **Job, v *JobView) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(a.recordFile(slot)), privateDir)
	}
	if err == nil {
		err = WriteFileAtomic(a.recordFile(slot), raw)
	}
	if err != nil {
		a.Log.Error("saving the job's record", "kind", v.Kind, "error", err)
	}
}

var writeAtomicFrom = atomicfile.Write

func WriteFileAtomic(path string, data []byte) error {
	return writeAtomicFrom(path, bytes.NewReader(data), privateFile)
}
