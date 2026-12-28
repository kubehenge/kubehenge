package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

// An administrator's save made from settings another has saved over since is refused. One made
// without a stamp, as the CLI makes it, is checked against nothing.
func TestSetupRefusesASaveMadeFromSettingsChangedMeanwhile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	var status struct {
		Settings      appliance.Settings `json:"settings"`
		SettingsStamp string             `json:"settingsStamp"`
	}
	decodeDemo(t, b.do("GET", "/api/setup", ""), &status)
	if status.SettingsStamp == "" {
		t.Fatal("the status carries no stamp of the saved settings")
	}
	// Documentation addresses, which no server answers, so the setup's DNS check only warns.
	save := func(dns string) *httptest.ResponseRecorder {
		s := status.Settings
		s.DNSServers = []string{dns}
		raw, err := json.Marshal(map[string]any{"settings": s, "passphrase": statePassphrase})
		if err != nil {
			t.Fatal(err)
		}
		return b.do("POST", "/api/setup", string(raw))
	}

	b.settingsStamp = status.SettingsStamp
	expect(t, save("192.0.2.2"), http.StatusAccepted)
	jobEnded(t, a)
	if a.SettingsStamp() == status.SettingsStamp {
		t.Fatal("the stamp did not change with the saved settings")
	}

	rec := save("192.0.2.3")
	expect(t, rec, http.StatusPreconditionFailed)
	if !strings.Contains(rec.Body.String(), "the management settings changed meanwhile. Reload and try again") {
		t.Errorf("the refusal = %s", rec.Body.String())
	}
	if got := a.SavedSettings().DNSServers; len(got) != 1 || got[0] != "192.0.2.2" {
		t.Errorf("the refused save changed the saved DNS servers to %v", got)
	}

	b.settingsStamp = a.SettingsStamp()
	expect(t, save("192.0.2.3"), http.StatusAccepted)
	jobEnded(t, a)

	b.settingsStamp = ""
	expect(t, save("192.0.2.4"), http.StatusAccepted)
	jobEnded(t, a)
}

// A client that does not know a switch leaves it out, which must not switch it back on.
func TestSetupKeepsASwitchThatASaveLeavesOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	save := func(headlampActions *bool) bool {
		s := *a.SavedSettings()
		s.HeadlampActions = headlampActions
		raw, err := json.Marshal(map[string]any{"settings": s, "passphrase": statePassphrase})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, b.do("POST", "/api/setup", string(raw)), http.StatusAccepted)
		jobEnded(t, a)
		return a.SavedSettings().OffersHeadlampActions()
	}
	if save(new(false)) || save(nil) {
		t.Error("a save that leaves the actions out switched them on")
	}
	if !save(new(true)) {
		t.Error("a save that switches the actions on left them off")
	}
}

// Restores saved on by someone else and not running stay saved, and refuse nobody who leaves them out.
func TestSetupRefusesNoSaveOverRestoresItLeftOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	save := func(etcdRestore *bool) *httptest.ResponseRecorder {
		s := *a.SavedSettings()
		s.EtcdRestore = etcdRestore
		raw, err := json.Marshal(map[string]any{"settings": s, "passphrase": statePassphrase})
		if err != nil {
			t.Fatal(err)
		}
		return b.do("POST", "/api/setup", string(raw))
	}
	expect(t, save(new(true)), http.StatusAccepted)
	jobEnded(t, a)
	writeManagement(t, a, "applied.json", `{"etcdRestore":false}`)
	withoutRestoreRight(h)

	expect(t, save(new(true)), http.StatusForbidden)
	expect(t, save(nil), http.StatusAccepted)
	jobEnded(t, a)
	saved, applied := a.SavedSettings().EtcdRestore, a.LastApplied().EtcdRestore
	if saved == nil || !*saved || applied == nil || *applied {
		t.Errorf("saved %v, applied %v, want restores still saved on and not started", saved, applied)
	}
}
