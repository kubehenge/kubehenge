package appliance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/release"
)

// archive builds a release archive whose files say which version they are.
func archive(t *testing.T, version string, extra ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"./bin/kubehenge": "binary " + version,
		"./share/kubehenge/management-cluster/main.tf":                 "module " + version,
		"./share/kubehenge/charts/kubehenge/Chart.yaml":                "chart " + version,
		"./share/kubehenge/appliance/kubehenge.service":                "unit " + version,
		"./share/kubehenge/appliance/kubehenge-update.service":         "updater " + version,
		"./share/kubehenge/appliance/kubehenge-update.path":            "path " + version,
		"./share/kubehenge/appliance/kubehenge-headlamp.service":       "headlamp " + version,
		"./share/kubehenge/appliance/kubehenge-headlamp.socket":        "socket " + version,
		"./share/kubehenge/appliance/kubehenge-headlamp-proxy.service": "proxy " + version,
		"./share/kubehenge/appliance/kubehenge-headlamp-env.path":      "envpath " + version,
		"./share/kubehenge/appliance/kubehenge-headlamp-env.service":   "envservice " + version,
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range extra {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tofuTarball is laid out as OpenTofu's own release archives are.
func tofuTarball(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range map[string]string{"LICENSE": "MPL", "tofu": body} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type releaseServer struct {
	url   string
	http  *http.Client
	key   ed25519.PublicKey
	priv  ed25519.PrivateKey
	files map[string][]byte
}

// newReleaseServer publishes 0.1.0 to 0.3.0 with a signed index. The 0.2.5 archive does not
// match its checksum.
func newReleaseServer(t *testing.T) *releaseServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rs := &releaseServer{key: pub, files: map[string][]byte{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := rs.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	rs.url, rs.http = srv.URL, srv.Client()
	tofu := tofuTarball(t, "tofu 1.14.0")
	tofuSum := sha256.Sum256(tofu)
	rs.files["/tofu.tar.gz"] = tofu
	ix := release.Index{Expires: time.Now().Add(release.Validity)}
	for _, v := range []string{"0.1.0", "0.2.0", "0.2.5", "0.3.0"} {
		a := archive(t, v)
		sum := sha256.Sum256(a)
		path := "/kubehenge_" + v + ".tar.gz"
		rs.files[path] = a
		if v == "0.2.5" {
			rs.files[path] = archive(t, "tampered")
		}
		r := release.Release{Version: v, URL: srv.URL + path, SHA256: hex.EncodeToString(sum[:])}
		if v == "0.2.0" {
			r.Tofu = &release.Artefact{Version: "1.14.0", URL: srv.URL + "/tofu.tar.gz", SHA256: hex.EncodeToString(tofuSum[:])}
		}
		ix.Releases = append(ix.Releases, r)
	}
	rs.priv = priv
	rs.publish(t, &ix)
	return rs
}

// publish signs ix and serves it as the index.
func (rs *releaseServer) publish(t *testing.T, ix *release.Index) {
	t.Helper()
	raw, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	rs.files["/index.json"] = raw
	rs.files["/index.json.sig"] = []byte(release.Sign(raw, rs.priv))
}

func newUpdater(t *testing.T, rs *releaseServer) (*Updater, *int) {
	t.Helper()
	root, spool := t.TempDir(), t.TempDir()
	for _, d := range []string{"usr/local/bin", "usr/local/share/kubehenge/management-cluster", "etc/systemd/system"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	installed := map[string]string{
		"usr/local/bin/kubehenge":                               "binary 0.1.0",
		"usr/local/share/kubehenge/management-cluster/main.tf":  "module 0.1.0",
		"usr/local/share/kubehenge/appliance/kubehenge.service": "unit 0.1.0",
		"etc/systemd/system/kubehenge.service":                  "unit 0.1.0",
	}
	for name, body := range installed {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(spool, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	return &Updater{
		Spool: Spool(spool), Index: rs.url + "/index.json", Root: root, HTTP: rs.http,
		Current: "0.1.0", Keys: []ed25519.PublicKey{rs.key}, ApplianceDir: t.TempDir(),
		Restart: func(context.Context) error { restarts++; return nil },
	}, &restarts
}

// The installer links /usr/bin/kubehenge to the binary for `pct exec`. The update replaces the
// file the link names, so the link must reach the new release.
func TestUpdateKeepsTheLinkOnPctExecPath(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	link := filepath.Join(u.Root, "usr", "bin", "kubehenge")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(u.binary("kubehenge"), link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := read(t, link); got != "binary 0.2.0" {
		t.Fatalf("the link reads %q", got)
	}
}

func TestUpdateWaitsForTheRunToEnd(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	running, err := LockJobs(u.ApplianceDir)
	if err != nil {
		t.Fatal(err)
	}
	err = u.Spool.Request(UpdateRequest{Version: "0.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	err = u.Run(context.Background())
	if !errors.Is(err, ErrBusy) || *restarts != 0 {
		t.Fatalf("update during a run: %v, restarts %d", err, *restarts)
	}
	if got := read(t, filepath.Join(u.Root, "usr", "local", "bin", "kubehenge")); got != "binary 0.1.0" {
		t.Fatalf("binary replaced during a run: %q", got)
	}
	running()
	err = u.Spool.Request(UpdateRequest{Version: "0.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	err = u.Run(context.Background())
	if err != nil || *restarts != 1 {
		t.Fatalf("update after the run: %v, restarts %d", err, *restarts)
	}
	// Released again, so the restarted interface can start runs.
	unlock, err := LockJobs(u.ApplianceDir)
	if err != nil {
		t.Fatalf("lock left held: %v", err)
	}
	unlock()
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // the test's own files
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdateToAVersion(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	bin, share := filepath.Join(u.Root, "usr", "local", "bin"), filepath.Join(u.Root, "usr", "local", "share")
	if got := read(t, filepath.Join(bin, "kubehenge")); got != "binary 0.2.0" {
		t.Fatalf("binary = %q", got)
	}
	if got := read(t, filepath.Join(share, "kubehenge", "management-cluster", "main.tf")); got != "module 0.2.0" {
		t.Fatalf("module = %q", got)
	}
	if got := read(t, filepath.Join(bin, "tofu")); got != "tofu 1.14.0" {
		t.Fatalf("tofu = %q", got)
	}
	if st, err := os.Stat(filepath.Join(bin, "tofu")); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o755 {
		t.Fatalf("tofu: %v, %v", st, err)
	}
	if left, _ := filepath.Glob(filepath.Join(share, ".kubehenge-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	for _, unit := range Units {
		if _, err := os.Stat(filepath.Join(u.Root, "etc", "systemd", "system", unit)); err != nil {
			t.Fatalf("unit %s: %v", unit, err)
		}
	}
	if st := u.Spool.Status(); st == nil || st.State != "succeeded" || st.From != "0.1.0" || st.To != "0.2.0" || *restarts != 1 {
		t.Fatalf("status = %+v, restarts %d", st, *restarts)
	}
	if _, err := os.Stat(filepath.Join(string(u.Spool), "requests", "upgrade.json")); !os.IsNotExist(err) {
		t.Fatal("the request was left in the spool")
	}
}

// installedIs checks that the binary, module, OpenTofu and interface unit in place are version's.
func installedIs(t *testing.T, u *Updater, version, tofu string) {
	t.Helper()
	share := filepath.Join(u.Root, "usr", "local", "share")
	for path, want := range map[string]string{
		u.binary("kubehenge"): "binary " + version,
		filepath.Join(share, "kubehenge", "management-cluster", "main.tf"):     "module " + version,
		filepath.Join(u.Root, "etc", "systemd", "system", "kubehenge.service"): "unit " + version,
	} {
		if got := read(t, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(u.Root, "etc", "systemd", "system", "kubehenge-update.path")); version == "0.1.0" && !os.IsNotExist(err) {
		t.Errorf("a unit only the new release has is left: %v", err)
	}
	if _, err := os.Stat(u.binary("tofu")); tofu == "" && !os.IsNotExist(err) {
		t.Errorf("OpenTofu the old release did not have is left: %v", err)
	} else if tofu != "" && read(t, u.binary("tofu")) != tofu {
		t.Errorf("tofu = %q, want %q", read(t, u.binary("tofu")), tofu)
	}
	if left, _ := filepath.Glob(filepath.Join(share, ".kubehenge-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// An upgrade whose interface does not serve is undone, and the status says so.
func TestUpdateRollsBack(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	serving := func() string { return read(t, u.binary("kubehenge")) }
	u.Healthy = func(context.Context) error {
		if serving() == "binary 0.2.0" {
			return errors.New("the interface did not answer within 2m0s")
		}
		return nil
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	err := u.Run(context.Background())
	want := "release 0.2.0 did not start: the interface did not answer within 2m0s; rolled back to 0.1.0"
	if err == nil || err.Error() != want || *restarts != 2 {
		t.Fatalf("update: %v, restarts %d", err, *restarts)
	}
	installedIs(t, u, "0.1.0", "")
	if st := u.Spool.Status(); st == nil || st.State != "failed" || st.From != "0.1.0" || st.To != "0.2.0" || st.Error != want || !st.RolledBack ||
		st.Step != StepCheck {
		t.Fatalf("status = %+v", st)
	}
	// Released again, so the interface can start runs.
	unlock, err := LockJobs(u.ApplianceDir)
	if err != nil {
		t.Fatalf("lock left held: %v", err)
	}
	unlock()

	// One that serves stays, and leaves nothing set aside.
	if err := u.Spool.Request(UpdateRequest{Version: "0.3.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	installedIs(t, u, "0.3.0", "")
}

func TestUpdateRollsBackWhenStopped(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	restarts := 0
	u.Restart = func(ctx context.Context) error { restarts++; return ctx.Err() }
	u.Healthy = func(ctx context.Context) error {
		if read(t, u.binary("kubehenge")) == "binary 0.2.0" {
			stop()
		}
		return ctx.Err()
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	err := u.Run(ctx)
	if err == nil || !strings.HasSuffix(err.Error(), "; rolled back to 0.1.0") || restarts != 2 {
		t.Fatalf("update: %v, restarts %d", err, restarts)
	}
	installedIs(t, u, "0.1.0", "")
}

// A download a power loss cut off does not count against the room an upgrade needs.
func TestUpdateClearsAnOldDownloadFirst(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	stale := filepath.Join(u.Root, "usr", "local", "share", ".kubehenge-download")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "kubehenge.tar.zst"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	u.FreeSpace = func(string) (uint64, error) {
		if _, err := os.Stat(stale); err == nil {
			return 0, nil
		}
		return 1 << 40, nil
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatalf("update after a cut-off download: %v", err)
	}
	installedIs(t, u, "0.2.0", "tofu 1.14.0")
}

// A disk without room for three times what is installed refuses the upgrade before it downloads
// or replaces anything.
func TestUpdateNeedsRoom(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	var asked string
	// What newUpdater installs: the binary, the module and a unit in the share directory.
	installed := uint64(len("binary 0.1.0") + len("module 0.1.0") + len("unit 0.1.0"))
	room := 3*installed + spareSpace - 1
	u.FreeSpace = func(path string) (uint64, error) { asked = path; return room, nil }
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	err := u.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the upgrade needs 64 MiB") || !strings.Contains(err.Error(), "pct resize") {
		t.Fatalf("update on a full disk: %v", err)
	}
	if asked != filepath.Join(u.Root, "usr", "local", "share") {
		t.Errorf("asked for the free space at %s", asked)
	}
	installedIs(t, u, "0.1.0", "")
	if *restarts != 0 {
		t.Errorf("restarted %d times", *restarts)
	}
	if st := u.Spool.Status(); st == nil || st.State != StateFailed || st.RolledBack {
		t.Errorf("status = %+v", st)
	}

	room++
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatalf("update with just enough room: %v", err)
	}
	installedIs(t, u, "0.2.0", "tofu 1.14.0")
}

// halfUpgraded leaves the software as a reboot leaves it halfway through an upgrade to 0.2.0: the
// old release set aside, the new binary and share directory in place, the units still the old ones.
func halfUpgraded(t *testing.T, u *Updater) {
	t.Helper()
	if _, err := u.setAside("0.2.0", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(u.share(), filepath.Join(u.aside(), "share")); err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(u.share(), "management-cluster", "main.tf")
	if err := os.MkdirAll(filepath.Dir(module), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{module: "module 0.2.0", u.binary("kubehenge"): "binary 0.2.0"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	u.write(&UpdateStatus{State: StateUpdating, From: "0.1.0", To: "0.2.0", Step: StepInstall})
}

// At the interface's next start, an upgrade cut off in the middle is undone: the old release is
// put back, the units reloaded, and the start fails once so that systemd runs the old units.
func TestRecoverUndoesAnUpgradeCutOff(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	reloads := 0
	u.Reload = func(context.Context) error { reloads++; return nil }
	halfUpgraded(t, u)

	unlock, err := LockJobs(u.ApplianceDir)
	if err != nil {
		t.Fatal(err)
	}
	if err = u.Recover(context.Background()); err != nil {
		t.Fatalf("Recover while an upgrade holds the lock: %v", err)
	}
	if got := read(t, u.binary("kubehenge")); got != "binary 0.2.0" {
		t.Fatalf("Recover undid an upgrade under way: binary %q", got)
	}
	unlock()

	err = u.Recover(context.Background())
	if !errors.Is(err, ErrRecovered) || !strings.Contains(err.Error(), "starts again on 0.1.0") {
		t.Fatalf("Recover = %v", err)
	}
	installedIs(t, u, "0.1.0", "")
	if reloads != 1 || *restarts != 0 {
		t.Errorf("%d reloads and %d restarts, want 1 and 0", reloads, *restarts)
	}
	st := u.Spool.Status()
	if st == nil || st.State != StateFailed || !st.RolledBack || st.To != "0.2.0" ||
		st.Error != "the appliance stopped during the upgrade to 0.2.0, so it rolled back to 0.1.0" {
		t.Errorf("status = %+v", st)
	}
	if err := u.Recover(context.Background()); err != nil {
		t.Errorf("Recover with nothing to undo: %v", err)
	}
}

// An upgrade cut off before it replaced anything is only recorded as failed.
func TestRecoverRecordsAnUpgradeCutOffBeforeTheSwap(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	u.Reload = func(context.Context) error { t.Error("reloaded with nothing put back"); return nil }
	u.write(&UpdateStatus{State: StateUpdating, From: "0.1.0", Step: StepDownload})
	if err := u.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := u.Spool.Status(); st == nil || st.State != StateFailed || st.RolledBack || !strings.Contains(st.Error, "before it replaced the software") {
		t.Errorf("status = %+v", st)
	}
	installedIs(t, u, "0.1.0", "")
}

// The updater's unit runs RecoverAfterStop after every end of the run. A run killed before it
// replaced anything leaves "updating", which becomes failed.
func TestRecoverAfterStopRecordsAKilledRun(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	u.write(&UpdateStatus{State: StateUpdating, From: "0.1.0", Step: StepDownload})
	if err := u.RecoverAfterStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := u.Spool.Status(); st == nil || st.State != StateFailed || st.RolledBack {
		t.Errorf("status = %+v", st)
	}
	if *restarts != 0 {
		t.Errorf("%d restarts with nothing put back", *restarts)
	}
}

// A run killed in the middle of the swap is undone and the interface restarted on the old release.
func TestRecoverAfterStopUndoesAKilledSwap(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	halfUpgraded(t, u)
	unlock, err := LockJobs(u.ApplianceDir)
	if err != nil {
		t.Fatal(err)
	}
	if err = u.RecoverAfterStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := read(t, u.binary("kubehenge")); got != "binary 0.2.0" || *restarts != 0 {
		t.Fatalf("undid an upgrade under way: binary %q, %d restarts", got, *restarts)
	}
	unlock()
	if err = u.RecoverAfterStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	installedIs(t, u, "0.1.0", "")
	if *restarts != 1 {
		t.Errorf("%d restarts, want 1", *restarts)
	}
	if st := u.Spool.Status(); st == nil || st.State != StateFailed || !st.RolledBack || st.To != "0.2.0" {
		t.Errorf("status = %+v", st)
	}
}

// After a run that ended itself, the stop changes nothing.
func TestRecoverAfterStopLeavesAFinishedRun(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, after := *restarts, *u.Spool.Status()
	if err := u.RecoverAfterStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := *u.Spool.Status(); got != after || *restarts != before {
		t.Errorf("status %+v, want %+v, and %d restarts, want %d", got, after, *restarts, before)
	}
	installedIs(t, u, "0.2.0", "tofu 1.14.0")

	if err := u.Spool.Request(UpdateRequest{Version: "0.2.5"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("the upgrade to 0.2.5 did not fail")
	}
	failed := *u.Spool.Status()
	if err := u.RecoverAfterStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := *u.Spool.Status(); got != failed {
		t.Errorf("a failed run's status changed: %+v, was %+v", got, failed)
	}
}

// The next request first puts back what an upgrade cut off in the middle set aside, instead of
// setting the half-new software aside over it.
func TestUpdateUndoesAnUpgradeCutOffFirst(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	halfUpgraded(t, u)
	if err := u.Spool.Request(UpdateRequest{Version: "0.3.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	installedIs(t, u, "0.3.0", "")
	if *restarts != 2 {
		t.Errorf("%d restarts, want one on the release put back and one on the new", *restarts)
	}

	// install.sh's own marker is left to install.sh, which knows its layout.
	if err := os.MkdirAll(u.aside(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(u.aside(), "shell-pending"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.3.0"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "install.sh --upgrade again") {
		t.Errorf("an upgrade over one install.sh left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(u.aside(), "shell-pending")); err != nil {
		t.Errorf("install.sh's software set aside is gone: %v", err)
	}
}

// An upgrade that does not begin is recorded as failed, so that the interface shows why.
func TestUpdateRefusalsAreRecordedAsFailed(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	if err := u.Run(context.Background()); err != nil || u.Spool.Status() != nil {
		t.Fatalf("no request: %v, status %+v", err, u.Spool.Status())
	}

	if err := os.MkdirAll(u.aside(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(u.aside(), "shell-pending"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.3.0"}); err != nil {
		t.Fatal(err)
	}
	err := u.Run(context.Background())
	if err == nil {
		t.Fatal("an upgrade over one install.sh left did not fail")
	}
	st := u.Spool.Status()
	if st == nil || st.State != StateFailed || st.From != u.Current || st.Error != err.Error() {
		t.Errorf("status = %+v, want failed with %q", st, err)
	}
}

func TestUpdateRefusedForAPendingSwapIsRecordedAsFailed(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	halfUpgraded(t, u)
	unlock, err := LockJobs(u.ApplianceDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err = u.Spool.Request(UpdateRequest{Version: "0.3.0"}); err != nil {
		t.Fatal(err)
	}
	err = u.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "It is undone once") {
		t.Fatalf("Run = %v", err)
	}
	if st := u.Spool.Status(); st == nil || st.State != StateFailed || st.Error != err.Error() {
		t.Errorf("status = %+v", st)
	}
}

func TestUpdateRollsBackAFailedRestart(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	if err := os.WriteFile(u.binary("tofu"), []byte("tofu 1.13.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	u.Restart = func(context.Context) error {
		restarts++
		// Each step is on record as it begins, for the interface to follow.
		if st := u.Spool.Status(); restarts == 1 && (st == nil || st.State != StateUpdating || st.Step != StepRestart) {
			t.Errorf("status while restarting = %+v", st)
		}
		if restarts == 1 {
			return errors.New("systemctl restart kubehenge.service: exit status 1")
		}
		return nil
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	err := u.Run(context.Background())
	if err == nil || !strings.HasSuffix(err.Error(), "; rolled back to 0.1.0") || restarts != 2 {
		t.Fatalf("update: %v, restarts %d", err, restarts)
	}
	installedIs(t, u, "0.1.0", "tofu 1.13.0")
	if st := u.Spool.Status(); st == nil || st.Step != StepRestart {
		t.Errorf("status = %+v, want it failed in %q", st, StepRestart)
	}
}

// When the old release does not serve either, the status says both.
func TestUpdateRollBackFails(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	u.Healthy = func(context.Context) error { return errors.New("the interface answered 502 Bad Gateway") }
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	err := u.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), ". Rolling back to 0.1.0 failed too: the interface answered 502") {
		t.Fatalf("update: %v", err)
	}
	installedIs(t, u, "0.1.0", "")
}

func TestUpdateByPolicy(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	u.Current = "0.3.0"
	if err := u.Spool.Request(UpdateRequest{Policy: release.PolicyKeepMachines}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := u.Spool.Status(); st == nil || st.State != "current" {
		t.Fatalf("status = %+v", st)
	}
	if got := read(t, filepath.Join(u.Root, "usr", "local", "bin", "kubehenge")); got != "binary 0.1.0" {
		t.Fatalf("binary changed to %q with nothing newer", got)
	}
}

func TestUpdateRefuses(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		current string
		req     UpdateRequest
		tamper  func(*testing.T, *releaseServer)
	}{
		"older":          {current: "0.2.0", req: UpdateRequest{Version: "0.1.0"}},
		"same":           {current: "0.2.0", req: UpdateRequest{Version: "0.2.0"}},
		"wrong checksum": {current: "0.1.0", req: UpdateRequest{Version: "0.2.5"}},
		"unsigned index": {current: "0.1.0", req: UpdateRequest{Version: "0.2.0"}, tamper: func(_ *testing.T, rs *releaseServer) {
			rs.files["/index.json.sig"] = []byte("AAAA")
		}},
		"unknown version": {current: "0.1.0", req: UpdateRequest{Version: "0.9.0"}},
		"dev build":       {current: "dev", req: UpdateRequest{Version: "0.2.0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rs := newReleaseServer(t)
			if c.tamper != nil {
				c.tamper(t, rs)
			}
			u, restarts := newUpdater(t, rs)
			u.Current = c.current
			if err := u.Spool.Request(c.req); err != nil {
				t.Fatal(err)
			}
			if err := u.Run(context.Background()); err == nil {
				t.Fatal("the upgrade went through")
			}
			if st := u.Spool.Status(); st == nil || st.State != "failed" || st.Error == "" {
				t.Fatalf("status = %+v", st)
			}
			if got := read(t, filepath.Join(u.Root, "usr", "local", "bin", "kubehenge")); got != "binary 0.1.0" || *restarts != 0 {
				t.Fatalf("binary = %q, restarts %d", got, *restarts)
			}
		})
	}
}

func TestUpdateRefusesBadRequests(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	for _, body := range []string{`{"version":"0.2.0","policy":"patch"}`, `{"policy":"off"}`, `{"policy":"minor"}`, `{}`, `{"version":"0.2.0","url":"https://evil"}`, `not json`} {
		u, _ := newUpdater(t, rs)
		if err := os.WriteFile(filepath.Join(string(u.Spool), "requests", "upgrade.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := u.Run(context.Background()); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	u, _ := newUpdater(t, rs)
	if err := u.Run(context.Background()); err != nil || u.Spool.Status() != nil {
		t.Fatalf("an empty spool: %v, status %+v", err, u.Spool.Status())
	}
}

func TestUpdateRefusesASymlinkedRequest(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the updater runs on Linux")
	}
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	target := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(target, []byte(`{"version":"0.2.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(string(u.Spool), "requests", "upgrade.json")); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("followed a symbolic link")
	}
}

func TestUnpackStaysInside(t *testing.T) {
	t.Parallel()
	for _, h := range []*tar.Header{
		{Name: "../escape", Typeflag: tar.TypeReg, Size: 0},
		{Name: "/etc/passwd", Typeflag: tar.TypeReg, Size: 0},
		{Name: "./share/link", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
		{Name: "share/../../escape", Typeflag: tar.TypeReg, Size: 0},
	} {
		file := filepath.Join(t.TempDir(), "archive.tar.gz")
		if err := os.WriteFile(file, archive(t, "x", h), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := unpack(file, t.TempDir()); err == nil {
			t.Errorf("unpacked %s", h.Name)
		}
	}
}

func TestUnpackFollowsNoLinkOut(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the updater runs on Linux")
	}
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "share")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "archive.tar.gz")
	h := &tar.Header{Name: "./share/escape", Typeflag: tar.TypeReg, Size: 0}
	if err := os.WriteFile(file, archive(t, "x", h), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unpack(file, dir); err == nil {
		t.Error("unpacked through a link out of the directory")
	}
	if _, err := os.Stat(filepath.Join(outside, "escape")); err == nil {
		t.Error("wrote outside the directory")
	}
}

// Whatever an archive's entry is called and whatever kind it is, unpacking writes nothing beside
// the directory it unpacks into.
func FuzzUnpackStaysInside(f *testing.F) {
	for _, s := range []struct {
		name string
		kind byte
	}{
		{"./bin/kubehenge", tar.TypeReg},
		{"./share/kubehenge/", tar.TypeDir},
		{"../escape", tar.TypeReg},
		{"share/../../escape", tar.TypeReg},
		{"/etc/escape", tar.TypeReg},
		{`..\escape`, tar.TypeReg},
		{"./share/link", tar.TypeSymlink},
	} {
		f.Add(s.name, s.kind, []byte("x"))
	}
	f.Fuzz(func(t *testing.T, name string, kind byte, body []byte) {
		if runtime.GOOS == "windows" {
			t.Skip("the updater runs on Linux")
		}
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		h := &tar.Header{Name: name, Typeflag: kind, Mode: 0o755, Size: int64(len(body)), Linkname: "../.."}
		if kind != tar.TypeReg {
			h.Size = 0
		}
		if tw.WriteHeader(h) != nil {
			return
		}
		if _, err := tw.Write(body[:h.Size]); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "archive.tar.gz")
		if err := os.WriteFile(file, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		parent := t.TempDir()
		dir := filepath.Join(parent, "dir")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = unpack(file, dir)
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Fatalf("unpacking %q (type %q) wrote beside its directory: %v", name, kind, entries)
		}
	})
}

// A second request queued while an upgrade runs is taken once the first has succeeded. It finds
// nothing newer and must leave the record of the upgrade that happened.
func TestUpdateSecondRequestKeepsTheSuccess(t *testing.T) {
	t.Parallel()
	for name, second := range map[string]UpdateRequest{
		"policy":  {Policy: release.PolicyKeepMachines},
		"version": {Version: "0.3.0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rs := newReleaseServer(t)
			u, _ := newUpdater(t, rs)
			if err := u.Spool.Request(UpdateRequest{Version: "0.3.0"}); err != nil {
				t.Fatal(err)
			}
			if err := u.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			again := *u
			again.Current = "0.3.0"
			if err := again.Spool.Request(second); err != nil {
				t.Fatal(err)
			}
			_ = again.Run(context.Background())
			if st := u.Spool.Status(); st == nil || st.State != StateSucceeded || st.From != "0.1.0" || st.To != "0.3.0" {
				t.Fatalf("status = %+v", st)
			}
		})
	}
}

// A rollback that fails after it began keeps the old release set aside, so the next run or start
// undoes it again from there.
func TestUpdateKeepsTheOldReleaseWhenRollBackFails(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	u.Healthy = func(context.Context) error {
		// The binary's place becomes a directory, which the rollback cannot copy over.
		if err := os.Remove(u.binary("kubehenge")); err != nil {
			t.Error(err)
		}
		if err := os.MkdirAll(filepath.Join(u.binary("kubehenge"), "x"), 0o700); err != nil {
			t.Error(err)
		}
		return errors.New("the interface did not answer")
	}
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	err := u.Run(context.Background())
	if err == nil || !exists(filepath.Join(u.aside(), pendingFile)) {
		t.Fatalf("update: %v, old release kept: %v", err, exists(filepath.Join(u.aside(), pendingFile)))
	}
	if err = os.RemoveAll(u.binary("kubehenge")); err != nil {
		t.Fatal(err)
	}
	u.Healthy = nil
	if err = u.RecoverAfterStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	installedIs(t, u, "0.1.0", "")
	if exists(u.aside()) {
		t.Error("the old release is still set aside after it was put back")
	}
}

// Where install.sh's script was cut off, the interface's start records it, once, for the interface to show.
func TestRecoverRecordsAnInstallScriptCutOff(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	if err := os.MkdirAll(u.aside(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(u.aside(), shellPendingFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := u.Recover(context.Background()); err != nil {
		t.Fatalf("Recover = %v", err)
	}
	st := u.Spool.Status()
	if st == nil || st.State != StateFailed || !strings.Contains(st.Error, "install.sh --upgrade") {
		t.Fatalf("status = %+v", st)
	}
	when := st.Time
	if err := u.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if again := u.Spool.Status(); !again.Time.Equal(when) {
		t.Error("the record was written again")
	}
}

func TestUpdateWhileTheInstallScriptRuns(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		req  UpdateRequest
		held bool
		want error
	}{
		"automatic":    {req: UpdateRequest{Policy: release.PolicyPatch}, held: true},
		"to a version": {req: UpdateRequest{Version: "0.2.0"}, held: true, want: errShellRunning},
		"cut off":      {req: UpdateRequest{Policy: release.PolicyPatch}, want: errShellCutOff},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, restarts := newUpdater(t, newReleaseServer(t))
			if err := os.MkdirAll(u.aside(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(u.aside(), shellPendingFile), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if c.held {
				unlock, err := LockJobs(u.ApplianceDir)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			}
			before := UpdateStatus{State: StateSucceeded, From: "0.0.9", To: u.Current}
			u.write(&before)
			if err := u.Spool.Request(c.req); err != nil {
				t.Fatal(err)
			}
			if err := u.Run(context.Background()); !errors.Is(err, c.want) || *restarts != 0 {
				t.Fatalf("Run = %v, restarts %d, want %v", err, *restarts, c.want)
			}
			if u.Spool.Pending() {
				t.Error("the request is still there")
			}
			st := u.Spool.Status()
			switch {
			case st == nil:
				t.Fatal("no status")
			case c.want == nil:
				if *st != before {
					t.Errorf("status = %+v, want it left as %+v", st, before)
				}
			case st.State != StateFailed || st.Error != c.want.Error():
				t.Errorf("status = %+v, want failed with %q", st, c.want)
			}
		})
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// watch records the status the interface sees as each file is asked for.
func watch(u *Updater) map[string]UpdateStatus {
	seen := map[string]UpdateStatus{}
	next := u.HTTP.Transport
	u.HTTP = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		var st UpdateStatus
		if now := u.Spool.Status(); now != nil {
			st = *now
		}
		seen[r.URL.Path] = st
		return next.RoundTrip(r)
	})}
	return seen
}

func TestUpdateByPolicyIsQuietWithoutTheIndex(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]*UpdateStatus{
		"no record":      nil,
		"earlier record": {State: StateSucceeded, From: "0.0.9", To: "0.1.0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, _ := newUpdater(t, newReleaseServer(t))
			if before != nil {
				u.write(before)
			}
			unchanged := func(when string) {
				st := u.Spool.Status()
				if before == nil && st != nil || before != nil && (st == nil || *st != *before) {
					t.Errorf("%s: status = %+v, want %+v", when, st, before)
				}
			}
			// A read that hangs until the updater is stopped.
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			u.HTTP = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				unchanged("while reading the index")
				stop()
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}
			if err := u.Spool.Request(UpdateRequest{Policy: release.PolicyPatch}); err != nil {
				t.Fatal(err)
			}
			if err := u.Run(ctx); err == nil {
				t.Fatal("an index that cannot be read is no error")
			}
			unchanged("after the run")
			if err := u.RecoverAfterStop(context.Background()); err != nil {
				t.Fatal(err)
			}
			unchanged("after the unit stopped")
		})
	}
}

func TestUpdateShowsUpdating(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		req               UpdateRequest
		current           string
		atIndex, download string
		end               string
	}{
		"by policy, never before it installs": {req: UpdateRequest{Policy: release.PolicyPatch}, current: "0.2.4", end: StateFailed},
		"by policy, never with nothing newer": {req: UpdateRequest{Policy: release.PolicyPatch}, current: "0.3.0", end: StateCurrent},
		"to a version, at once":               {req: UpdateRequest{Version: "0.2.5"}, current: "0.2.4", atIndex: StateUpdating, download: StateUpdating, end: StateFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, _ := newUpdater(t, newReleaseServer(t))
			u.Current = c.current
			seen := watch(u)
			if err := u.Spool.Request(c.req); err != nil {
				t.Fatal(err)
			}
			_ = u.Run(context.Background())
			if got := seen["/index.json"].State; got != c.atIndex {
				t.Errorf("state while reading the index = %q, want %q", got, c.atIndex)
			}
			// The 0.2.5 archive fails its checksum, after the download began.
			if st, asked := seen["/kubehenge_0.2.5.tar.gz"]; asked != (c.end == StateFailed) || st.State != c.download {
				t.Errorf("status at the download = %+v, asked %t", st, asked)
			}
			if st := u.Spool.Status(); st == nil || st.State != c.end {
				t.Errorf("status = %+v, want %s", st, c.end)
			}
		})
	}
}

func TestUpdateByPolicyShowsUpdatingOnceItInstalls(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	publishPatch(t, rs)
	u, _ := newUpdater(t, rs)
	u.Current = "0.2.0"
	seen := watch(u)
	var atRestart *UpdateStatus
	u.Restart = func(context.Context) error { atRestart = u.Spool.Status(); return nil }
	if err := runPolicy(t, u); err != nil {
		t.Fatal(err)
	}
	if st := seen["/0.2.1.tar.gz"]; st.State != "" {
		t.Errorf("status at the download = %+v", st)
	}
	if atRestart == nil || atRestart.State != StateUpdating || atRestart.To != "0.2.1" {
		t.Errorf("status at the restart = %+v", atRestart)
	}
}

func TestUpdateByPolicyDoesNotRetryARollBack(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	publishPatch(t, rs)
	u, restarts := newUpdater(t, rs)
	u.Current = "0.2.0"
	u.Healthy = func(context.Context) error {
		if *restarts%2 == 1 {
			return errors.New("no answer")
		}
		return nil
	}
	if err := runPolicy(t, u); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("first run = %v", err)
	}
	rolledBack := u.Spool.Status()
	if err := runPolicy(t, u); err != nil || *restarts != 2 {
		t.Fatalf("second run = %v, restarts %d", err, *restarts)
	}
	if st := u.Spool.Status(); st == nil || *st != *rolledBack {
		t.Fatalf("status = %+v, want %+v kept", st, rolledBack)
	}
	// A click still tries it.
	if err := u.Spool.Request(UpdateRequest{Version: "0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); !errors.Is(err, ErrRolledBack) || *restarts != 4 {
		t.Fatalf("named run = %v, restarts %d", err, *restarts)
	}
}

func TestUpdateByPolicyKeepsTheTimeOfARepeatedFailure(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, _ := newUpdater(t, rs)
	u.Current = "0.2.4"
	if err := runPolicy(t, u); err == nil {
		t.Fatal("the upgrade went through")
	}
	first := u.Spool.Status()
	if first == nil || first.State != StateFailed || first.To != "0.2.5" {
		t.Fatalf("status = %+v", first)
	}
	if err := runPolicy(t, u); err == nil {
		t.Fatal("the upgrade went through")
	}
	if st := u.Spool.Status(); st == nil || !st.Time.Equal(first.Time) || st.To != first.To {
		t.Fatalf("status = %+v, want the time of %+v", st, first)
	}
}

func TestUpdateByPolicyDuringARunIsNoFailure(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	u, restarts := newUpdater(t, rs)
	u.Current = "0.2.0"
	unlock, err := LockJobs(u.ApplianceDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	publishPatch(t, rs)
	if err = runPolicy(t, u); !errors.Is(err, ErrBusy) || *restarts != 0 {
		t.Fatalf("Run = %v, restarts %d", err, *restarts)
	}
	if st := u.Spool.Status(); st != nil {
		t.Fatalf("status = %+v", st)
	}
}

func TestUpdateByPolicyGivesWayToAClick(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	publishPatch(t, rs)
	u, restarts := newUpdater(t, rs)
	u.Current, u.poll = "0.2.0", time.Millisecond
	next := u.HTTP.Transport
	var hung atomic.Bool
	u.HTTP = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/0.2.1.tar.gz" && hung.CompareAndSwap(false, true) {
			if err := u.Spool.Request(UpdateRequest{Version: "0.2.1"}); err != nil {
				return nil, err
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return next.RoundTrip(r)
	})}
	if err := runPolicy(t, u); err != nil {
		t.Fatalf("automatic run = %v", err)
	}
	if st := u.Spool.Status(); st != nil || !u.Spool.Pending() || *restarts != 0 {
		t.Fatalf("status = %+v, restarts %d", st, *restarts)
	}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := u.Spool.Status(); st == nil || st.State != StateSucceeded || st.To != "0.2.1" || *restarts != 1 {
		t.Fatalf("status = %+v, restarts %d", st, *restarts)
	}
}

func TestUpdateByPolicyTriesACutOffInstallAgain(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	publishPatch(t, rs)
	u, restarts := newUpdater(t, rs)
	u.Current = "0.2.0"
	u.write(&UpdateStatus{State: StateFailed, From: "0.2.0", To: "0.2.1", RolledBack: true, Step: StepInstall})
	if err := runPolicy(t, u); err != nil || *restarts != 1 {
		t.Fatalf("Run = %v, restarts %d", err, *restarts)
	}
}

func runPolicy(t *testing.T, u *Updater) error {
	t.Helper()
	if err := u.Spool.Request(UpdateRequest{Policy: release.PolicyPatch}); err != nil {
		t.Fatal(err)
	}
	return u.Run(context.Background())
}

// publishPatch makes the index name one patch release of 0.2.
func publishPatch(t *testing.T, rs *releaseServer) {
	t.Helper()
	a := archive(t, "0.2.1")
	sum := sha256.Sum256(a)
	rs.files["/0.2.1.tar.gz"] = a
	rs.publish(t, &release.Index{Expires: time.Now().Add(release.Validity), Releases: []release.Release{
		{Version: "0.2.1", URL: rs.url + "/0.2.1.tar.gz", SHA256: hex.EncodeToString(sum[:])},
	}})
}

func TestUpdateByPolicyRecordsAFullDisk(t *testing.T) {
	t.Parallel()
	rs := newReleaseServer(t)
	publishPatch(t, rs)
	u, _ := newUpdater(t, rs)
	u.Current = "0.2.0"
	u.FreeSpace = func(string) (uint64, error) { return 0, nil }
	if err := u.Spool.Request(UpdateRequest{Policy: release.PolicyPatch}); err != nil {
		t.Fatal(err)
	}
	if err := u.Run(context.Background()); err == nil {
		t.Fatal("the upgrade went through")
	}
	if st := u.Spool.Status(); st == nil || st.State != StateFailed || !strings.Contains(st.Error, "pct resize") {
		t.Fatalf("status = %+v", st)
	}
}

func TestUpdateByPolicyLeavesTheAnswerToAWaitingRequest(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		current string
		busy    bool
		before  *UpdateStatus
	}{
		"nothing newer":        {current: "0.3.0"},
		"busy":                 {current: "0.2.0", busy: true},
		"busy, earlier record": {current: "0.2.0", busy: true, before: &UpdateStatus{State: StateFailed, From: "0.2.0", Error: "no"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rs := newReleaseServer(t)
			u, _ := newUpdater(t, rs)
			u.Current = c.current
			if c.busy {
				publishPatch(t, rs)
				unlock, err := LockJobs(u.ApplianceDir)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			}
			if c.before != nil {
				u.write(c.before)
			}
			// A person asks while the index is read.
			next := u.HTTP.Transport
			u.HTTP = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/index.json" {
					if err := u.Spool.Request(UpdateRequest{Version: "0.3.0"}); err != nil {
						t.Error(err)
					}
				}
				return next.RoundTrip(r)
			})}
			if err := u.Spool.Request(UpdateRequest{Policy: release.PolicyPatch}); err != nil {
				t.Fatal(err)
			}
			if err := u.Run(context.Background()); err != nil {
				t.Fatalf("Run = %v", err)
			}
			st := u.Spool.Status()
			if c.before == nil && st != nil || c.before != nil && (st == nil || *st != *c.before) {
				t.Errorf("status = %+v, want %+v", st, c.before)
			}
			if !u.Spool.Pending() {
				t.Error("the waiting request is gone")
			}
		})
	}
}
