package appliance

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/release"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	maxRequest   = 4 << 10
	maxIndex     = 1 << 20
	maxSignature = 4 << 10
	maxArchive   = 512 << 20
)

const (
	StateUpdating = "updating"
	StateCurrent  = "current"
)

type UpdateRequest struct {
	Version string         `json:"version,omitempty"`
	Policy  release.Policy `json:"policy,omitempty"`
}

type UpdateStatus struct {
	State      string    `json:"state"`
	From       string    `json:"from,omitempty"`
	To         string    `json:"to,omitempty"`
	Time       time.Time `json:"time"`
	Error      string    `json:"error,omitempty"`
	RolledBack bool      `json:"rolledBack,omitempty"`
	Step       string    `json:"step,omitempty"`
}

const (
	StepIndex    = "Read the release index"
	StepDownload = "Download the release"
	StepInstall  = "Install"
	StepRestart  = "Restart the interface"
	StepCheck    = "Check that it serves"
)

var UpdateSteps = []string{StepIndex, StepDownload, StepInstall, StepRestart, StepCheck}

type Spool string

func (s Spool) StatusPath() string { return filepath.Join(string(s), "status.json") }

func (s Spool) Request(r UpdateRequest) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encoding the upgrade request: %w", err)
	}
	return WriteFileAtomic(filepath.Join(s.requests(), "upgrade.json"), raw)
}

func (s Spool) Status() *UpdateStatus {
	raw, err := os.ReadFile(s.StatusPath())
	if err != nil {
		return nil
	}
	var st UpdateStatus
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	return &st
}

func (s Spool) Pending() bool {
	_, err := os.Lstat(filepath.Join(s.requests(), "upgrade.json"))
	return err == nil
}

func (s Spool) Working() bool {
	unlock, err := tryLock(string(s))
	if err == nil {
		unlock()
	}
	return errors.Is(err, errLocked)
}

func (s Spool) requests() string { return filepath.Join(string(s), "requests") }

type Updater struct {
	Spool        Spool
	Index        string
	Root         string
	HTTP         *http.Client
	Restart      func(ctx context.Context) error
	Reload       func(ctx context.Context) error
	ApplianceDir string
	Current      string
	Keys         []ed25519.PublicKey
	Healthy      func(ctx context.Context) error
	FreeSpace    func(path string) (uint64, error)

	status *UpdateStatus
	poll   time.Duration
}

func (u *Updater) Run(ctx context.Context) error {
	if unlock, err := tryLock(string(u.Spool)); err == nil {
		defer unlock()
	}
	req, ok, err := u.take()
	if err != nil {
		return u.refuse(err)
	}
	if !ok {
		return nil
	}
	if err = u.recoverRestarting(ctx); err != nil {
		return u.refuse(fmt.Errorf("undoing an earlier upgrade cut off in the middle: %w", err))
	}
	if exists(filepath.Join(u.aside(), pendingFile)) {
		return u.refuse(errors.New("an earlier upgrade was cut off in the middle. It is undone once the management cluster run ends. Ask again then"))
	}
	if exists(filepath.Join(u.aside(), shellPendingFile)) {
		err = u.shellUpgrade()
		if errors.Is(err, errShellRunning) && req.Version == "" {
			return nil
		}
		if err != nil {
			return u.refuse(err)
		}
	}
	return u.carryOut(ctx, req)
}

var ErrRecovered = errors.New("undone")

func (u *Updater) Recover(ctx context.Context) error {
	p, undone, err := u.undoCutOff()
	if err != nil || !undone {
		return err
	}
	if err = u.Reload(ctx); err != nil {
		return err
	}
	return fmt.Errorf("the upgrade to %s was cut off in the middle and is %w, so the interface starts again on %s", p.To, ErrRecovered, p.From)
}

func (u *Updater) RecoverAfterStop(ctx context.Context) error {
	return u.recoverRestarting(ctx)
}

func (u *Updater) carryOut(ctx context.Context, req UpdateRequest) error {
	prev := u.Spool.Status()
	done := prev != nil && prev.State == StateSucceeded && prev.To == u.Current
	if done && u.notNewer(req.Version) {
		return nil
	}
	st := UpdateStatus{State: StateUpdating, From: u.Current, Time: time.Now(), Step: StepIndex}
	u.status = &st
	defer func() { u.status = nil }()
	named := req.Version != ""
	if named {
		u.write(&st)
	}
	err := u.update(ctx, req, prev)
	if !named && (st.Step == StepIndex || st.Step == StepDownload) && u.Spool.Pending() {
		return nil
	}
	st.Time = time.Now()
	switch {
	case err != nil:
		if !named && (st.To == "" || errors.Is(err, ErrBusy)) {
			return err
		}
		recordFailure(&st, prev, req, err)
	case st.To == "":
		if done || !named && u.rolledBack(prev) {
			if named {
				u.write(prev)
			}
			return nil
		}
		st.State = StateCurrent
	default:
		st.State = StateSucceeded
	}
	u.write(&st)
	return err
}

func recordFailure(st, prev *UpdateStatus, req UpdateRequest, err error) {
	if req.Version == "" && failedBefore(prev, st) {
		st.Time = prev.Time
	}
	st.State, st.Error, st.RolledBack = StateFailed, err.Error(), errors.Is(err, ErrRolledBack)
}

func (u *Updater) rolledBack(prev *UpdateStatus) bool {
	return prev != nil && prev.State == StateFailed && prev.RolledBack && prev.Step != StepInstall && prev.From == u.Current
}

func (u *Updater) untilAsked(ctx context.Context, req UpdateRequest) (context.Context, context.CancelFunc) {
	if req.Version != "" {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		tick := time.NewTicker(cmp.Or(u.poll, time.Second))
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if u.Spool.Pending() {
					cancel()
				}
			}
		}
	}()
	return ctx, cancel
}

func failedBefore(prev, st *UpdateStatus) bool {
	return (st.Step == StepIndex || st.Step == StepDownload) && prev != nil && prev.State == StateFailed &&
		!prev.RolledBack && prev.From == st.From && prev.To == st.To
}

func (u *Updater) refuse(err error) error {
	u.write(&UpdateStatus{State: StateFailed, From: u.Current, Time: time.Now(), Error: err.Error()})
	return err
}

func (u *Updater) notNewer(version string) bool {
	want, err := release.ParseVersion(version)
	if err != nil {
		return false
	}
	cur, err := release.ParseVersion(u.Current)
	return err == nil && !cur.Less(want)
}

func (u *Updater) take() (UpdateRequest, bool, error) {
	p := filepath.Join(u.Spool.requests(), "upgrade.json")
	f, err := os.OpenFile(p, os.O_RDONLY|noFollow, 0) //nolint:gosec // a fixed name in the spool, opened without following links
	if errors.Is(err, fs.ErrNotExist) {
		return UpdateRequest{}, false, nil
	}
	if err != nil {
		_ = os.Remove(p)
		return UpdateRequest{}, false, fmt.Errorf("upgrade request: %w", err)
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(p)
	}()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxRequest {
		return UpdateRequest{}, false, errors.New("upgrade request: not a small regular file")
	}
	var req UpdateRequest
	dec := json.NewDecoder(io.LimitReader(f, maxRequest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return UpdateRequest{}, false, fmt.Errorf("upgrade request: %w", err)
	}
	switch {
	case req.Version != "" && req.Policy == "":
	case req.Version == "" && (req.Policy == release.PolicyKeepMachines || req.Policy == release.PolicyPatch):
	default:
		return UpdateRequest{}, false, errors.New("upgrade request: a version or a policy of keep-machines or patch")
	}
	return req, true, nil
}

func (u *Updater) at(step string) {
	if u.status != nil {
		u.status.Step = step
		u.write(u.status)
	}
}

func (u *Updater) write(st *UpdateStatus) {
	raw, err := json.Marshal(st)
	if err == nil {
		err = writeAtomicFrom(u.Spool.StatusPath(), bytes.NewReader(raw), publicFile)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kubehenge update: status:", err)
	}
}

func FetchIndex(ctx context.Context, client *http.Client, url string, keys []ed25519.PublicKey) (*release.Index, error) {
	index, err := get(ctx, client, url, maxIndex)
	if err != nil {
		return nil, err
	}
	sig, err := get(ctx, client, url+".sig", maxSignature)
	if err != nil {
		return nil, err
	}
	ix, err := release.Parse(index, string(sig), keys)
	if err != nil {
		return nil, fmt.Errorf("the release index at %s: %w", url, err)
	}
	return ix, nil
}

func (u *Updater) update(ctx context.Context, req UpdateRequest, prev *UpdateStatus) error {
	fetching, stop := u.untilAsked(ctx, req)
	defer stop()
	ix, err := FetchIndex(fetching, u.HTTP, u.Index, u.Keys)
	if err != nil {
		return err
	}
	if w := ix.Warning(time.Now()); w != "" {
		fmt.Fprintln(os.Stderr, "kubehenge update:", w)
	}
	var r *release.Release
	if req.Version != "" {
		r, err = ix.Find(u.Current, req.Version)
		if err != nil {
			return fmt.Errorf("release %s: %w", req.Version, err)
		}
	} else {
		r = ix.Newest(u.Current, req.Policy)
	}
	if r == nil || req.Version == "" && u.rolledBack(prev) && prev.To == r.Version {
		return nil
	}
	u.status.To = r.Version
	downloads := filepath.Join(u.Root, "usr", "local", "share", ".kubehenge-download")
	if err = os.RemoveAll(downloads); err != nil {
		return fmt.Errorf("preparing the download directory: %w", err)
	}
	if err = u.checkSpace(); err != nil {
		return err
	}
	if err = os.MkdirAll(downloads, privateDir); err != nil {
		return fmt.Errorf("preparing the download directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(downloads) }()
	u.status.Step = StepDownload
	if req.Version != "" {
		u.write(u.status)
	}
	archive, err := download(fetching, u.HTTP, r.URL, r.SHA256, downloads)
	if err != nil {
		return err
	}
	tofu := ""
	if r.Tofu != nil {
		tofu, err = downloadTofu(fetching, u.HTTP, r.Tofu, downloads)
		if err != nil {
			return err
		}
	}
	unlock, err := LockJobs(u.ApplianceDir)
	if err != nil {
		return err
	}
	defer unlock()
	if req.Version == "" && u.Spool.Pending() {
		return context.Canceled
	}
	return u.replace(ctx, r.Version, archive, tofu)
}

const (
	mebibyte      = 1 << 20
	spareSpace    = 64 * mebibyte
	upgradeCopies = 3
)

func (u *Updater) checkSpace() error {
	var installed uint64
	for _, p := range []string{u.share(), u.binary("kubehenge"), u.binary("tofu")} {
		err := filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
				installed += uint64(info.Size()) //nolint:gosec // a file's size is never negative
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("measuring the installed software: %w", err)
		}
	}
	free := u.FreeSpace
	if free == nil {
		free = diskFree
	}
	return checkRoom(free, filepath.Dir(u.share()), upgradeCopies*installed+spareSpace, "the upgrade")
}

func diskFree(p string) (uint64, error) {
	_, f, err := backupstore.DiskUse(p)
	return f, err //nolint:wrapcheck // DiskUse names the path
}

func checkRoom(free func(string) (uint64, error), dir string, need uint64, what string) error {
	have, err := free(dir)
	if err != nil {
		return nil //nolint:nilerr // the check is a forewarning, not the only guard
	}
	if have < need {
		return fmt.Errorf("the appliance has %d MiB free and %s needs %d MiB. Free space in it, or grow its disk with: pct resize <ctid> rootfs +4G", have/mebibyte, what, need/mebibyte)
	}
	return nil
}

func (u *Updater) binary(name string) string {
	return filepath.Join(u.Root, "usr", "local", "bin", name)
}

func (u *Updater) share() string { return filepath.Join(u.Root, "usr", "local", "share", "kubehenge") }

func (u *Updater) replace(ctx context.Context, version, archive, tofu string) error {
	sw, err := u.setAside(version, tofu)
	if err != nil {
		return err
	}
	defer func() {
		if !sw.unrestored {
			_ = os.RemoveAll(sw.aside)
		}
	}()
	u.at(StepInstall)
	err = u.install(archive, sw.aside)
	if err == nil && tofu != "" {
		err = copyAtomic(tofu, u.binary("tofu"), publicExecutable)
	}
	if err == nil {
		sw.restarted = true
		u.at(StepRestart)
		err = u.Restart(ctx)
	}
	if err == nil && u.Healthy != nil {
		u.at(StepCheck)
		err = u.Healthy(ctx)
	}
	if err == nil {
		return nil
	}
	if sw.restarted {
		err = fmt.Errorf("release %s did not start: %w", version, err)
	}
	return sw.rollBack(ctx, err)
}

type swap struct {
	u               *Updater
	aside           string
	tofu, restarted bool
	unrestored      bool
}

func (u *Updater) aside() string {
	return filepath.Join(u.Root, "usr", "local", "share", ".kubehenge-rollback")
}

const pendingFile = "pending.json"

const shellPendingFile = "shell-pending"

var errShellCutOff = errors.New("an upgrade by install.sh was cut off in the middle. Run install.sh --upgrade again, which undoes it first")

var errShellRunning = errors.New("install.sh is upgrading the appliance now. Ask again once it has finished")

func (u *Updater) shellUpgrade() error {
	unlock, err := LockJobs(u.ApplianceDir)
	if errors.Is(err, ErrBusy) {
		return errShellRunning
	}
	if err != nil {
		return err
	}
	unlock()
	if exists(filepath.Join(u.aside(), shellPendingFile)) {
		return errShellCutOff
	}
	return nil
}

type pendingSwap struct {
	From string `json:"from"`
	To   string `json:"to"`
	Tofu bool   `json:"tofu,omitempty"`
}

func (u *Updater) setAside(version, tofu string) (*swap, error) {
	sw := &swap{u: u, aside: u.aside(), tofu: tofu != ""}
	err := os.RemoveAll(sw.aside)
	if err == nil {
		err = os.MkdirAll(sw.aside, privateDir)
	}
	if err != nil {
		return nil, fmt.Errorf("setting the installed software aside: %w", err)
	}
	names := []string{"kubehenge"}
	if sw.tofu {
		names = append(names, "tofu")
	}
	for _, name := range names {
		err = copyAtomic(u.binary(name), filepath.Join(sw.aside, name), publicExecutable)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("setting the installed software aside: %w", err)
		}
	}
	raw, err := json.Marshal(pendingSwap{From: u.Current, To: version, Tofu: sw.tofu})
	if err == nil {
		err = WriteFileAtomic(filepath.Join(sw.aside, pendingFile), raw)
	}
	if err != nil {
		return nil, fmt.Errorf("setting the installed software aside: %w", err)
	}
	return sw, nil
}

func (u *Updater) recoverRestarting(ctx context.Context) error {
	_, undone, err := u.undoCutOff()
	if err != nil || !undone {
		return err
	}
	if err = u.Restart(ctx); err != nil {
		return err
	}
	if u.Healthy != nil {
		return u.Healthy(ctx)
	}
	return nil
}

func (u *Updater) undoCutOff() (pendingSwap, bool, error) {
	unlock, err := LockJobs(u.ApplianceDir)
	if errors.Is(err, ErrBusy) {
		return pendingSwap{}, false, nil
	}
	if err != nil {
		return pendingSwap{}, false, err
	}
	defer unlock()
	raw, err := os.ReadFile(filepath.Join(u.aside(), pendingFile))
	if errors.Is(err, fs.ErrNotExist) {
		if exists(filepath.Join(u.aside(), shellPendingFile)) {
			if st := u.Spool.Status(); st == nil || st.State != StateFailed || st.Error != errShellCutOff.Error() {
				u.write(&UpdateStatus{State: StateFailed, From: u.Current, Time: time.Now(), Error: errShellCutOff.Error()})
			}
			return pendingSwap{}, false, nil
		}
		if st := u.Spool.Status(); st != nil && st.State == StateUpdating {
			st.State, st.Time = StateFailed, time.Now()
			st.Error = "the appliance stopped during the upgrade, before it replaced the software"
			u.write(st)
		}
		return pendingSwap{}, false, nil
	}
	var p pendingSwap
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	if err != nil {
		return p, false, fmt.Errorf("reading the upgrade cut off in the middle: %w", err)
	}
	sw := &swap{u: u, aside: u.aside(), tofu: p.Tofu}
	if err = sw.restore(); err != nil {
		return p, false, fmt.Errorf("undoing the upgrade to %s, cut off in the middle: %w", p.To, err)
	}
	if err = os.RemoveAll(sw.aside); err != nil {
		return p, false, fmt.Errorf("undoing the upgrade to %s: %w", p.To, err)
	}
	u.write(&UpdateStatus{
		State: StateFailed, From: p.From, To: p.To, Time: time.Now(), RolledBack: true, Step: StepInstall,
		Error: fmt.Sprintf("the appliance stopped during the upgrade to %s, so it rolled back to %s", p.To, p.From),
	})
	return p, true, nil
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (sw *swap) rollBack(ctx context.Context, cause error) error {
	ctx = context.WithoutCancel(ctx)
	u := sw.u
	err := sw.restore()
	sw.unrestored = err != nil
	if err == nil && sw.restarted {
		err = u.Restart(ctx)
		if err == nil && u.Healthy != nil {
			err = u.Healthy(ctx)
		}
	}
	if err != nil {
		return fmt.Errorf("%w. Rolling back to %s failed too: %w", cause, u.Current, err)
	}
	return fmt.Errorf("%w; %w to %s", cause, ErrRolledBack, u.Current)
}

var ErrRolledBack = errors.New("rolled back")

func (sw *swap) restore() error {
	u := sw.u
	if err := copyAtomic(filepath.Join(sw.aside, "kubehenge"), u.binary("kubehenge"), publicExecutable); err != nil {
		return err
	}
	if sw.tofu {
		if err := putBack(filepath.Join(sw.aside, "tofu"), u.binary("tofu"), publicExecutable); err != nil {
			return err
		}
	}
	old := filepath.Join(sw.aside, "share")
	if _, err := os.Stat(old); err == nil {
		if err := os.RemoveAll(u.share()); err != nil {
			return fmt.Errorf("removing the new software: %w", err)
		}
		if err := os.Rename(old, u.share()); err != nil {
			return fmt.Errorf("putting the software back: %w", err)
		}
	}
	for _, name := range Units {
		if err := putBack(filepath.Join(u.share(), "appliance", name), filepath.Join(u.Root, "etc", "systemd", "system", name), publicFile); err != nil {
			return err
		}
	}
	return nil
}

func putBack(src, dest string, mode os.FileMode) error {
	err := copyAtomic(src, dest, mode)
	if errors.Is(err, fs.ErrNotExist) {
		err = os.Remove(dest)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("putting %s back: %w", filepath.Base(dest), err)
	}
	return nil
}

func (u *Updater) install(archive, aside string) error {
	staging := filepath.Join(u.Root, "usr", "local", "share", ".kubehenge-staging")
	err := os.RemoveAll(staging)
	if err != nil {
		return fmt.Errorf("clearing the staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()
	err = unpack(archive, staging)
	if err == nil {
		err = checkUnpacked(staging)
	}
	if err != nil {
		return err
	}
	err = os.Rename(u.share(), filepath.Join(aside, "share"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("setting the installed software aside: %w", err)
	}
	err = os.Rename(filepath.Join(staging, "share", "kubehenge"), u.share())
	if err != nil {
		return fmt.Errorf("putting the new software in place: %w", err)
	}
	err = copyAtomic(filepath.Join(staging, "bin", "kubehenge"), u.binary("kubehenge"), publicExecutable)
	if err != nil {
		return err
	}
	return u.installUnits()
}

func (u *Updater) installUnits() error {
	for _, name := range Units {
		err := copyAtomic(filepath.Join(u.share(), "appliance", name), filepath.Join(u.Root, "etc", "systemd", "system", name), publicFile)
		if err != nil {
			return err
		}
	}
	return nil
}

var Units = []string{
	"kubehenge.service", "kubehenge-update.service", "kubehenge-update.path",
	"kubehenge-headlamp.service", "kubehenge-headlamp.socket", "kubehenge-headlamp-proxy.service",
	"kubehenge-headlamp-env.path", "kubehenge-headlamp-env.service",
}

func checkUnpacked(staging string) error {
	for _, need := range []string{"bin/kubehenge", "share/kubehenge/management-cluster", "share/kubehenge/appliance/kubehenge.service"} {
		if _, err := os.Stat(filepath.Join(staging, filepath.FromSlash(need))); err != nil {
			return fmt.Errorf("the release archive has no %s", need)
		}
	}
	return nil
}

func downloadTofu(ctx context.Context, client *http.Client, t *release.Artefact, dir string) (string, error) {
	tarball, err := download(ctx, client, t.URL, t.SHA256, dir)
	if err != nil {
		return "", err
	}
	tofu := filepath.Join(dir, "tofu")
	err = extractFile(tarball, "tofu", tofu)
	if err != nil {
		return "", fmt.Errorf("OpenTofu %s: %w", t.Version, err)
	}
	return tofu, nil
}

func download(ctx context.Context, client *http.Client, url, want, dir string) (string, error) {
	var name string
	err := templates.Retrying(ctx, downloadAttempts, retryDelay, func() error {
		var err error
		name, err = downloadOnce(ctx, client, url, want, dir)
		return err
	})
	return name, err //nolint:wrapcheck // try's own error, which names the address
}

func downloadOnce(ctx context.Context, client *http.Client, url, want, dir string) (string, error) {
	resp, err := fetch(ctx, client, url)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	f, err := os.CreateTemp(dir, "download-*")
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	sum := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, sum), io.LimitReader(resp.Body, maxArchive+1))
	err = f.Close()
	switch {
	case copyErr != nil:
		err = templates.Transient(fmt.Errorf("GET %s: %w", url, copyErr))
	case err != nil:
		err = fmt.Errorf("GET %s: %w", url, err)
	case n > maxArchive:
		err = fmt.Errorf("GET %s: larger than %d bytes", url, maxArchive)
	case hex.EncodeToString(sum.Sum(nil)) != strings.ToLower(want):
		err = fmt.Errorf("%s does not match the checksum in the signed index", url)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func extractFile(archive, name, dest string) error {
	tr, closeArchive, err := openTarball(archive)
	if err != nil {
		return err
	}
	defer closeArchive()
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the archive holds no %s", name)
		}
		if err != nil {
			return fmt.Errorf("reading the archive: %w", err)
		}
		if h.Typeflag == tar.TypeReg && path.Clean(strings.TrimPrefix(h.Name, "./")) == name {
			return writeAtomicFrom(dest, io.LimitReader(tr, maxArchive), privateFile)
		}
	}
}

func copyAtomic(src, dest string, mode os.FileMode) error {
	f, err := os.Open(src) //nolint:gosec // the updater's own files
	if err != nil {
		return fmt.Errorf("installing %s: %w", filepath.Base(dest), err)
	}
	defer func() { _ = f.Close() }()
	return writeAtomicFrom(dest, f, mode)
}

func unpack(archive, dir string) error {
	tr, closeArchive, err := openTarball(archive)
	if err != nil {
		return err
	}
	defer closeArchive()
	if err = os.MkdirAll(dir, privateDir); err != nil {
		return fmt.Errorf("unpacking the release archive: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("unpacking the release archive: %w", err)
	}
	defer func() { _ = root.Close() }()
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the release archive: %w", err)
		}
		if err := unpackEntry(tr, h, root); err != nil {
			return err
		}
	}
}

func unpackEntry(r io.Reader, h *tar.Header, root *os.Root) error {
	name := path.Clean(strings.TrimPrefix(h.Name, "./"))
	if name == "." {
		return nil
	}
	target := filepath.FromSlash(name)
	if !filepath.IsLocal(target) {
		return fmt.Errorf("the release archive holds %q, outside itself", h.Name)
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if err := root.MkdirAll(target, publicDir); err != nil {
			return fmt.Errorf("unpacking %s: %w", h.Name, err)
		}
		return nil
	case tar.TypeReg:
		if err := root.MkdirAll(filepath.Dir(target), publicDir); err != nil {
			return fmt.Errorf("unpacking %s: %w", h.Name, err)
		}
		mode := os.FileMode(publicFile)
		if h.Mode&anyExecute != 0 {
			mode = publicExecutable
		}
		f, err := root.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return fmt.Errorf("unpacking %s: %w", h.Name, err)
		}
		_, err = io.Copy(f, io.LimitReader(r, maxArchive))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("unpacking %s: %w", h.Name, err)
		}
		return nil
	default:
		return fmt.Errorf("the release archive holds %q, which is neither a file nor a directory", h.Name)
	}
}

func openTarball(archive string) (*tar.Reader, func(), error) {
	f, err := os.Open(archive) //nolint:gosec // the updater's own download
	if err != nil {
		return nil, nil, fmt.Errorf("opening the archive: %w", err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s: %w", archive, err)
	}
	return tar.NewReader(gz), func() { _ = f.Close() }, nil
}

func get(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	var body []byte
	err := templates.Retrying(ctx, downloadAttempts, retryDelay, func() error {
		resp, err := fetch(ctx, client, url)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return templates.Transient(fmt.Errorf("GET %s: %w", url, err))
		}
		return nil
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // try's own error, which names the address
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", url, limit)
	}
	return body, nil
}

const (
	downloadAttempts = 5
	retryDelay       = time.Second
)

var stallTimeout = 2 * time.Minute //nolint:gochecknoglobals // a test shortens it

var errStalled = errors.New("nothing arrived for two minutes")

type watchedBody struct {
	io.ReadCloser

	cause func() error
	timer *time.Timer
	stop  context.CancelCauseFunc
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.timer.Reset(stallTimeout)
	}
	if err != nil && errors.Is(b.cause(), errStalled) {
		err = errStalled
	}
	return n, err
}

func (b *watchedBody) Close() error {
	b.timer.Stop()
	b.stop(nil)
	return b.ReadCloser.Close() //nolint:wrapcheck // the body's own error
}

func fetch(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	if !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("%s is not https", url)
	}
	parent := ctx
	ctx, stop := context.WithCancelCause(ctx)
	timer := time.AfterFunc(stallTimeout, func() { stop(errStalled) })
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		timer.Stop()
		stop(nil)
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		timer.Stop()
		if errors.Is(context.Cause(ctx), errStalled) {
			err = errStalled
		}
		stop(nil)
		return nil, templates.MarkPassing(parent, fmt.Errorf("downloading %s: %w", url, err)) //nolint:wrapcheck // MarkPassing marks the error it is given
	}
	resp.Body = &watchedBody{ReadCloser: resp.Body, cause: func() error { return context.Cause(ctx) }, timer: timer, stop: stop}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		err = fmt.Errorf("GET %s: %s", url, resp.Status)
		if templates.TransientStatus(resp.StatusCode) {
			return nil, templates.Transient(err) //nolint:wrapcheck // Transient marks the error it is given
		}
		if resp.StatusCode == http.StatusProxyAuthRequired {
			return nil, templates.ProxyRefusal(err) //nolint:wrapcheck // ProxyRefusal marks the error it is given
		}
		return nil, err
	}
	return resp, nil
}

func ReloadUnits(ctx context.Context) error {
	if out, err := exec.CommandContext(ctx, "systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func RestartService(ctx context.Context) error {
	for _, args := range [][]string{{"daemon-reload"}, {"restart", "kubehenge.service"}} {
		if out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil { //nolint:gosec // fixed arguments
			return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
