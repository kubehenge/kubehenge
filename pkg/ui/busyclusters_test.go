package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// keepBusy makes a cluster that a Talos upgrade keeps busy.
func keepBusy(t *testing.T, h *harness, name string) {
	t.Helper()
	c := noted(provisioner.TalosUpgradingAnnotation)
	c.Name = name
	if err := h.kube.Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticManagementUpgradeWaitsForBusyClusters(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a := withManagementCluster(t, h)
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	manual := a.Current().Started
	upgradeHour(t, up)
	h.clock = time.Date(2026, 10, 14, 4, 0, 0, 0, time.UTC)
	upgraded(t, a)
	keepBusy(t, h, "web")

	h.server.applyDueManagement()
	if j := a.Current(); j.Automatic || !j.Started.Equal(manual) {
		t.Fatalf("ran while a cluster was busy: %+v", j)
	}

	var found notifyFound
	h.server.findUpgradeWait(&found)
	if len(found.problems) != 1 || !strings.Contains(found.problems[0].Text, "web") || !strings.Contains(found.problems[0].Text, provisioner.TalosUpgradingAnnotation) {
		t.Fatalf("the wait was not noticed: %+v", found.problems)
	}

	c := noted(provisioner.TalosUpgradingAnnotation)
	c.Name = "web"
	if err := h.kube.Delete(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	h.server.applyDueManagement()
	if j := jobEnded(t, a); !j.Automatic || j.State != "succeeded" {
		t.Fatalf("the run once none was busy: %+v", j)
	}
}

func TestManagementRestoreNeedsConfirmationWhileClustersAreBusy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withManagementCluster(t, h)
	keepBusy(t, h, "web")
	keepBusy(t, h, "db")
	b := h.browser()
	b.signIn("admin@pve")
	restore := "/api/appliance/etcd-backups/snapshots/x.db.age/restore"

	rec := b.do("POST", restore, `{"passphrase":"`+statePassphrase+`"}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "db, web") || !strings.Contains(rec.Body.String(), "Confirm to restore anyway") {
		t.Fatalf("refused with %s", rec.Body)
	}
	rec = b.do("POST", restore, `{"passphrase":"`+statePassphrase+`","confirm":true}`)
	if strings.Contains(rec.Body.String(), "Confirm to restore anyway") {
		t.Fatalf("refused although confirmed: %s", rec.Body)
	}
}

func TestSetupReadNamesBusyClusters(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	read := func() []string {
		rec := b.do("GET", "/api/setup", "")
		expect(t, rec, http.StatusOK)
		var v setupView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.BusyClusters
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("busy with none: %v", got)
	}
	keepBusy(t, h, "web")
	if got := read(); len(got) != 1 || got[0] != "web" {
		t.Fatalf("busy: %v", got)
	}
}
