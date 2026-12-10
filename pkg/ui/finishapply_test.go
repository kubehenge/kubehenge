package ui

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// finished waits for what a request starts in the background to meet cond.
func finished(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not finished: %s", what)
		}
	}
}

func grantSysConsole(h *harness, user string) {
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	h.accounts.grants[user]["/"] = append(h.accounts.grants[user]["/"], haPrivilege)
}

func releasedCount(h *harness) int {
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	return len(h.accounts.released)
}

// An apply the interface restarted after leaves the clusters in HA with no token to remove them.
// The next request of someone who may remove them finishes it, once, and only then drops the marker.
func TestARequestFinishesTheHAReleaseAnApplyLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	grantSysConsole(h, "admin@pve")
	marker := filepath.Join(a.Dir, "management", "ha-release")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gone := func() bool { _, err := os.Stat(marker); return err != nil }

	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("GET", "/api/session", ""), http.StatusOK)
	if releasedCount(h) != 0 || gone() {
		t.Fatalf("someone without the right released: %d, marker gone %v", releasedCount(h), gone())
	}

	release := make(chan struct{})
	busy := &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: time.Now()}
	if err := a.BuildTemplate(busy, nil, func(context.Context, *appliance.Job) error { <-release; return nil }); err != nil {
		t.Fatal(err)
	}
	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("GET", "/api/session", ""), http.StatusOK)
	if releasedCount(h) != 0 || gone() {
		t.Fatalf("released while the appliance was busy: %d", releasedCount(h))
	}
	close(release)
	finished(t, "the build", func() bool { return !a.Busy() })

	var wg sync.WaitGroup
	for range 2 {
		b := h.browser()
		b.signIn("admin@pve")
		wg.Go(func() { b.do("GET", "/api/session", "") })
	}
	wg.Wait()
	finished(t, "the release", gone)
	expect(t, admin.do("GET", "/api/session", ""), http.StatusOK)
	if got := releasedCount(h); got != 1 {
		t.Errorf("released %d times", got)
	}
}

// An apply the interface restarted after never switched automatic upgrades on. The next request of
// someone who may set up does, or says why not when a passphrase is needed.
func TestARequestFinishesTheAutomaticUpgradesAnApplyLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "upgrades-pending"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("GET", "/api/session", ""), http.StatusOK)
	if !a.UpgradesPending() || a.UnattendedOn() != nil {
		t.Fatal("someone who may not set up switched them on")
	}
	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("GET", "/api/session", ""), http.StatusOK)
	finished(t, "the marker", func() bool { return !a.UpgradesPending() })
	if a.PassphraseRequired() {
		if got := a.UnattendedChoice().Failed; got == "" || a.UnattendedOn() != nil {
			t.Errorf("a passphrase is needed: %q, kept %v", got, a.UnattendedOn())
		}
	} else if a.UnattendedOn() == nil {
		t.Error("automatic upgrades are still off")
	}
}
