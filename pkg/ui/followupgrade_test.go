package ui

import (
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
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
