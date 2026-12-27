package cli

import (
	"strings"
	"testing"
	"time"
)

const (
	upgradeUpdating  = `{"state":"updating","from":"0.1.0","to":"0.2.0","time":"2027-03-02T12:00:00Z","step":"Install"}`
	upgradeSucceeded = `{"state":"succeeded","from":"0.1.0","to":"0.2.0","time":"2027-03-02T12:00:00Z","step":"Check that it serves"}`
	upgradeRolled    = `{"state":"failed","from":"0.1.0","to":"0.2.0","time":"2027-03-02T12:00:00Z","rolledBack":true,"error":"release 0.2.0 did not start"}`
)

func TestApplianceUpgradeWaitsUntilItSucceeds(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.upgradeStatuses = []string{upgradeUpdating, upgradeSucceeded}
	out, err := f.run(f.args("admin@pve", "upgrade", "0.2.0")...)
	if err != nil || !strings.Contains(out, "upgrade: Install") {
		t.Errorf("upgrade: %v\n%s", err, out)
	}
}

func TestApplianceUpgradeFailsWithTheReasonWhenRolledBack(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.upgradeStatuses = []string{upgradeRolled}
	_, err := f.run(f.args("admin@pve", "upgrade", "0.2.0")...)
	if err == nil || !strings.Contains(err.Error(), "rolled back to 0.1.0") || !strings.Contains(err.Error(), "release 0.2.0 did not start") {
		t.Errorf("upgrade = %v, want the roll back and its reason", err)
	}
}

func TestApplianceUpgradeStopsAtTheTimeout(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.upgradeStatuses = []string{upgradeUpdating}
	_, err := f.run(f.args("admin@pve", "upgrade", "0.2.0", "--timeout", "1ms")...)
	if err == nil || !strings.Contains(err.Error(), "which goes on in the appliance") || !strings.Contains(err.Error(), "did not end within 1ms") {
		t.Errorf("upgrade = %v, want it to say the upgrade goes on", err)
	}
}

func TestApplianceUpgradeRidesOutTheRestart(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.failUpgrades = 2
	f.upgradeStatuses = []string{upgradeSucceeded}
	if _, err := f.run(f.args("admin@pve", "upgrade", "0.2.0")...); err != nil {
		t.Errorf("upgrade = %v, want the failed reads ridden out", err)
	}
}

func TestApplianceUpgradeEndingTheLoginIsNoFailure(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.upgradeEndsLogin = true
	out, err := f.run(f.args("admin@pve", "upgrade", "0.2.0")...)
	if err != nil || !strings.Contains(out, "ended this sign-in") {
		t.Errorf("upgrade: %v\n%s", err, out)
	}
}

// A read the interface refuses for the upgrade under way is the upgrade's own answer.
func TestApplianceUpgradeSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	// Two polls, each of which asks three times.
	f.upgradeHolds = 2 * pollTries
	f.upgradeStatuses = []string{`{"state":"succeeded","from":"0.1.0","to":"0.2.0","time":"2027-03-02T12:00:00Z"}`}
	out, err := f.run(f.args("admin@pve", "upgrade", "0.2.0")...)
	if err != nil || strings.Count(out, "upgrade: Download the release") != 1 {
		t.Errorf("upgrade: %v\n%s", err, out)
	}
	if applianceUpgradeWait < 24*time.Hour {
		t.Errorf("the wait gives up on a slow download after %s", applianceUpgradeWait)
	}
}

func TestApplianceUpgradeNoWaitReturnsAtOnce(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "upgrade", "0.2.0", "--no-wait")...)
	if err != nil || out != "Upgrading to 0.2.0\n" || f.upgradeReads != 1 {
		t.Errorf("upgrade --no-wait: %v, %q, %d reads", err, out, f.upgradeReads)
	}
}

func TestApplianceSettingsSetNoWaitDoesNotFollowTheRun(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	pem := "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----"
	out, err := f.run(f.args("admin@pve", "settings", "set", "--site-ca-file", writeTemp(t, pem), "--passphrase-file", writeTemp(t, "right"), "--no-wait")...)
	if err != nil || strings.Contains(out, "Applied the settings") {
		t.Errorf("set --no-wait: %v\n%s", err, out)
	}
}

func TestApplianceSettingsSetWaitsForTheRun(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	pem := "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----"
	out, err := f.run(f.args("admin@pve", "settings", "set", "--site-ca-file", writeTemp(t, pem), "--passphrase-file", writeTemp(t, "right"))...)
	if err != nil || !strings.HasSuffix(out, "Applied the settings\n") {
		t.Errorf("set: %v\n%s", err, out)
	}
}

func TestApplianceCancelWaitsForTheRunToEnd(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "cancel")...)
	if err != nil || !strings.HasSuffix(out, "The run ended: succeeded\n") {
		t.Errorf("cancel: %v\n%q", err, out)
	}
}
