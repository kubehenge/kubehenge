package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/release"
)

// followed waits for the run a request started on its own, after the one that was last.
func followed(t *testing.T, a *appliance.Appliance, last time.Time) *appliance.JobView {
	t.Helper()
	for ; ; time.Sleep(10 * time.Millisecond) {
		if j := a.Current(); j != nil && j.Started.After(last) {
			return jobEnded(t, a)
		}
	}
}

func TestManagementUpgradeFollowsTheApplianceUpgrade(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	before := a.Current().Started
	h.clock = time.Now()
	b := h.browser()
	b.signIn("admin@pve")

	// Not behind: nothing starts.
	expect(t, b.do("GET", "/api/setup", ""), 200)
	if a.Followed() != "" || !a.Current().Started.Equal(before) {
		t.Fatalf("started while up to date: %q, %+v", a.Followed(), a.Current())
	}

	released(t, a)
	expect(t, b.do("GET", "/api/setup", ""), 200)
	j := followed(t, a, before)
	if j.State != "succeeded" || j.Automatic || j.User != "admin@pve" || a.Followed() != "0.2.0" {
		t.Fatalf("the run: %+v, followed %q", j, a.Followed())
	}
	if got := setupUpgrade(t, b); got == nil || got.Behind {
		t.Fatalf("after the run: %+v", got)
	}
}

// A start is recorded before it is made, so that a failed one, a refused one, or one cut off by a
// restart is never made again on its own.
func TestManagementUpgradeIsNotFollowedTwice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	before := a.Current().Started
	released(t, a)
	if err := a.RecordFollowed("0.2.0"); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("GET", "/api/setup", ""), 200)
	expect(t, b.do("GET", "/api/setup", ""), 200)
	time.Sleep(50 * time.Millisecond)
	if !a.Current().Started.Equal(before) {
		t.Fatalf("started again: %+v", a.Current())
	}
}

// While the appliance's upgrade finishes its checks the button says so and no start is made or
// recorded. The next request after the lock is free starts it.
func TestManagementUpgradeWaitsForTheApplianceUpgradeToFinish(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	before := a.Current().Started
	released(t, a)
	unlock, err := appliance.LockJobs(a.Dir)
	if err != nil {
		t.Fatal(err)
	}
	h.clock = time.Now()
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("GET", "/api/setup", ""), 200)
	if got := h.server.applianceBlocks(true)[actionManagementUpgrade].Why; got != "Appliance upgrade finishing its checks" {
		t.Fatalf("the button's reason: %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	if a.Followed() != "" || !a.Current().Started.Equal(before) {
		t.Fatalf("started under the lock: %q, %+v", a.Followed(), a.Current())
	}

	unlock()
	expect(t, b.do("GET", "/api/setup", ""), 200)
	if j := followed(t, a, before); j.State != "succeeded" {
		t.Fatalf("after the lock: %+v", j)
	}
}

// Someone who may not apply, or a state that needs its passphrase, starts nothing and records no try.
func TestManagementUpgradeIsOnlyFollowedWhereItCan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	before := a.Current().Started
	released(t, a)
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("GET", "/api/setup", ""), 200)
	requireStatePassphrase(t, a)
	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("GET", "/api/setup", ""), 200)
	time.Sleep(50 * time.Millisecond)
	if a.Followed() != "" || !a.Current().Started.Equal(before) {
		t.Fatalf("started: %q, %+v", a.Followed(), a.Current())
	}
}

// With automatic upgrades on, the upgrader starts the first run at once, outside its hour, and
// the hour rule holds for any later one.
func TestAutomaticManagementUpgradeStartsAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	// The clock is at nine and the upgrade hour is three.
	released(t, a)
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	if !h.server.followPending() {
		t.Fatal("nothing pending though behind")
	}
	h.server.applyDueManagement()
	if j := jobEnded(t, a); !j.Automatic || j.State != "succeeded" || a.Followed() != "0.2.0" {
		t.Fatalf("the automatic run: %+v, followed %q", j, a.Followed())
	}
	if h.server.followPending() {
		t.Fatal("pending after the start")
	}
}

func TestAutomaticManagementUpgradeWaitsForTheUpdater(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a := withManagementCluster(t, h)
	released(t, a)
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	asked, answer := make(chan struct{}, 8), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-answer
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	if err := up.Spool.Request(appliance.UpdateRequest{Policy: release.PolicyPatch}); err != nil {
		t.Fatal(err)
	}
	updater := &appliance.Updater{
		Spool: up.Spool, Index: srv.URL + "/index.json", HTTP: srv.Client(), Root: t.TempDir(),
		ApplianceDir: a.Dir, Current: up.Current, Keys: up.Keys,
	}
	ended := make(chan error, 1)
	go func() { ended <- updater.Run(context.Background()) }()
	<-asked

	before := a.Current().Started
	h.server.applyDueManagement()
	if up.Spool.Pending() || !a.Current().Started.Equal(before) || !h.server.followPending() {
		t.Errorf("started while the updater fetches: %+v", a.Current())
	}
	close(answer)
	if err := <-ended; err == nil {
		t.Fatal("the updater read an index that was not there")
	}
	h.server.applyDueManagement()
	if j := followed(t, a, before); !j.Automatic {
		t.Fatalf("after the updater: %+v", j)
	}
}

// A script's API token request starts nothing: only a person signing in does.
func TestManagementUpgradeIsNotFollowedForAToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	before := a.Current().Started
	released(t, a)
	script := &browser{h: h, token: "admin@pve!ci=secret"} //nolint:gosec // the fake accounts' own
	expect(t, script.do("GET", "/api/setup", ""), 200)
	time.Sleep(50 * time.Millisecond)
	if a.Followed() != "" || !a.Current().Started.Equal(before) {
		t.Fatalf("a token request started it: %q, %+v", a.Followed(), a.Current())
	}
}

// A user who lacks a right the saved settings need is left alone, with nothing recorded, and the
// next user who holds every right starts it.
func TestManagementUpgradeWaitsForAUserWithEveryRight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	before := a.Current().Started
	released(t, a)
	path := filepath.Join(a.Dir, "management", "settings.json")
	raw, err := os.ReadFile(path) //nolint:gosec // the test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err = json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	settings["proxmoxHA"] = true
	if raw, err = json.Marshal(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h.accounts.mu.Lock()
	h.accounts.passwords["root@pve"] = "secret"
	h.accounts.grants["root@pve"] = map[string][]string{"/": append(append([]string{}, h.accounts.grants["admin@pve"]["/"]...), haPrivilege)}
	h.accounts.mu.Unlock()

	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("GET", "/api/setup", ""), 200)
	time.Sleep(50 * time.Millisecond)
	if a.Followed() != "" || !a.Current().Started.Equal(before) {
		t.Fatalf("started without the HA right: %q, %+v", a.Followed(), a.Current())
	}

	root := h.browser()
	root.signIn("root@pve")
	expect(t, root.do("GET", "/api/setup", ""), 200)
	if j := followed(t, a, before); j.User != "root@pve" || a.Followed() != "0.2.0" {
		t.Fatalf("the run: %+v, followed %q", j, a.Followed())
	}
}

// An automatic run that stops for want of an administrator is started once with the session of the
// next user who holds the rights, with the kept passphrase.
func TestManagementUpgradeThatNeedsAnAdministratorStartsWithTheirSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	released(t, a)
	plan := `{"resource_changes":[{"address":"module.management.proxmox_acl.ha[0]","type":"proxmox_acl","change":{"actions":["create"]}}]}`
	if err := os.WriteFile(filepath.Join(a.Dir, "plan.json"), []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.KeepUnattended(appliance.Unattended{Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve", Narrow: true, Roles: appliance.UpgraderRolesDigest()}); err != nil {
		t.Fatal(err)
	}
	requireStatePassphrase(t, a)
	h.server.applyDueManagement()
	stopped := jobEnded(t, a)
	if stopped.Error != appliance.ErrNeedsAdministrator.Error() {
		t.Fatalf("the automatic run: %+v", stopped)
	}
	h.clock = time.Now()
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("GET", "/api/setup", ""), 200)
	if a.SessionStarts("0.2.0") != 0 || !a.Current().Started.Equal(stopped.Started) {
		t.Fatalf("started without the rights: %+v", a.Current())
	}

	controlPlane(t, h.kube, "kubehenge-cp-1")
	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("GET", "/api/setup", ""), 200)
	h.server.finishing.Wait()
	if a.SessionStarts("0.2.0") != 0 || !a.Current().Started.Equal(stopped.Started) {
		t.Fatalf("started with a node down: %+v", a.Current())
	}
	if got := managementView(t, admin).Waiting; !strings.Contains(got, "kubehenge-cp-1") {
		t.Fatalf("waiting = %q", got)
	}
	h.server.finishing.Wait()

	controlPlane(t, h.kube, "")
	h.clock = h.clock.Add(time.Minute)
	expect(t, admin.do("GET", "/api/setup", ""), 200)
	if j := followed(t, a, stopped.Started); j.State != "succeeded" || j.Automatic || j.User != "admin@pve" || a.SessionStarts("0.2.0") != 1 {
		t.Fatalf("the session's run: %+v", j)
	}
}

// A session's run cut off by a restart starts again with the next one, twice at most.
func TestASessionsRunCutOffByARestartStartsAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	upgraded(t, a)
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	controlPlane(t, h.kube, "")
	h.clock = time.Now()
	b := h.browser()
	b.signIn("admin@pve")
	for _, starts := range []int{sessionRestarts + 1, sessionRestarts} {
		again := starts == sessionRestarts
		if err := a.RecordSessionStarts("0.2.0", starts, time.Time{}); err != nil {
			t.Fatal(err)
		}
		cut := []byte(`{"kind":"apply","user":"admin@pve","state":"running","started":"2026-10-13T09:00:00Z"}`)
		if err := os.WriteFile(filepath.Join(a.Dir, "management", "last-apply.json"), cut, 0o600); err != nil {
			t.Fatal(err)
		}
		a.LoadLast()
		expect(t, b.do("GET", "/api/setup", ""), 200)
		h.server.finishing.Wait()
		if got := a.SessionStarts("0.2.0") == starts+1; got != again {
			t.Fatalf("after %d starts: started %t", starts, got)
		}
	}
	jobEnded(t, a)
}

// stoppedForAnAdministrator is an automatic run that stopped for want of an administrator.
func stoppedForAnAdministrator(t *testing.T, h *harness) *appliance.Appliance {
	t.Helper()
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	released(t, a)
	plan := `{"resource_changes":[{"address":"module.management.proxmox_acl.ha[0]","type":"proxmox_acl","change":{"actions":["create"]}}]}`
	if err := os.WriteFile(filepath.Join(a.Dir, "plan.json"), []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve", Narrow: true, Roles: appliance.UpgraderRolesDigest()}); err != nil {
		t.Fatal(err)
	}
	h.server.applyDueManagement()
	if j := jobEnded(t, a); j.Error != appliance.ErrNeedsAdministrator.Error() {
		t.Fatalf("the automatic run: %+v", j)
	}
	controlPlane(t, h.kube, "")
	h.clock = time.Now()
	return a
}

// A session's run cut off, with a later automatic run in its place before anyone signs in, starts
// with the next session all the same.
func TestAnAutomaticRunDoesNotUseUpASessionsCutOffStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := stoppedForAnAdministrator(t, h)
	if err := a.RecordSessionStarts("0.2.0", 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	stopped := a.Current()
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("GET", "/api/setup", ""), 200)
	if j := followed(t, a, stopped.Started); j.Automatic || a.SessionStarts("0.2.0") != 2 {
		t.Fatalf("the session's run: %+v", j)
	}
}

// onLog calls seen with each line logged that holds msg.
type onLog struct {
	slog.Handler

	msg  string
	seen func()
}

//nolint:gocritic // slog.Handler passes the record by value
func (o onLog) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, o.msg) {
		o.seen()
	}
	return nil
}

func (onLog) Enabled(context.Context, slog.Level) bool { return true }

// The start is recorded only after the check of the nodes, so a restart during it loses nothing, and
// a wait is looked at once a minute and logged once.
func TestASessionsStartWaitsBeforeItIsRecorded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := stoppedForAnAdministrator(t, h)
	controlPlane(t, h.kube, "kubehenge-cp-1")
	h.server.upgradeWait.Store(nil)
	h.server.waitLogged.Store(nil)
	var lines, recorded int
	h.server.Log = slog.New(onLog{Handler: h.server.Log.Handler(), msg: "waits for its nodes", seen: func() {
		lines++
		recorded += a.SessionStarts("0.2.0")
	}})
	b := h.browser()
	b.signIn("admin@pve")
	for range 3 {
		expect(t, b.do("GET", "/api/setup", ""), 200)
		h.server.finishing.Wait()
		h.clock = h.clock.Add(40 * time.Second)
	}
	if lines != 1 || recorded != 0 || a.SessionStarts("0.2.0") != 0 {
		t.Fatalf("logged %d times, recorded %d during the check", lines, recorded)
	}
}

// Someone who could upgrade before restores were on by default still does, with them left off.
func TestManagementUpgradeLeavesEtcdRestoreOffWithoutTheRight(t *testing.T) {
	t.Parallel()
	for name, running := range map[string]bool{"a cluster without restores": false, "a cluster with restores": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			withUpgrades(t, h)
			a := withManagementCluster(t, h)
			writeManagement(t, a, "applied.json", fmt.Sprintf(`{"release":"0.1.0","etcdRestore":%t}`, running))
			withoutRestoreRight(h)
			released(t, a)
			before := a.Current().Started
			h.clock = time.Now()
			b := h.browser()
			b.signIn("admin@pve")
			rec := b.do("GET", "/api/setup", "")
			expect(t, rec, http.StatusOK)
			if got := strings.Contains(rec.Body.String(), `"etcdRestoreLeftOff":true`); got == running {
				t.Errorf("left off = %v: %s", got, rec.Body)
			}
			if running {
				if a.Followed() != "" || !a.Current().Started.Equal(before) {
					t.Fatalf("started without the right: %+v", a.Current())
				}
				return
			}
			if j := followed(t, a, before); j.State != "succeeded" {
				t.Fatalf("the run: %+v", j)
			}
			if got := a.LastApplied(); got.EtcdRestore == nil || *got.EtcdRestore || a.SavedSettings().EtcdRestore != nil {
				t.Errorf("applied %+v, saved %+v", got, a.SavedSettings())
			}
			if rec := b.do("GET", "/api/setup", ""); !strings.Contains(rec.Body.String(), `"etcdRestoreOff":true`) {
				t.Errorf("not told that restores are off: %s", rec.Body)
			}
		})
	}
}
