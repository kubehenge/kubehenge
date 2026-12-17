package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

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

func TestAutomaticManagementUpgradeStartsAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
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
