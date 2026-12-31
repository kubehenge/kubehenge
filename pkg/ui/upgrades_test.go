package ui

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/release"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

func withUpgrades(t *testing.T, h *harness) *Upgrades {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ix := release.Index{Expires: h.clock.Add(release.Validity)}
	for _, v := range []string{"0.3.0", "0.1.0", "0.2.0", "0.1.4"} {
		ix.Releases = append(ix.Releases, release.Release{Version: v, URL: "https://example.org/" + v, SHA256: strings.Repeat("0", 64)})
	}
	raw, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	sig := release.Sign(raw, priv)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sig") {
			_, _ = w.Write([]byte(sig))
			return
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	spool := t.TempDir()
	if err := os.MkdirAll(filepath.Join(spool, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	up := &Upgrades{
		Spool: appliance.Spool(spool), Index: srv.URL + "/index.json", HTTP: srv.Client(),
		SettingsPath: filepath.Join(t.TempDir(), "upgrades.json"), Now: func() time.Time { return h.clock },
		Current: "0.1.0", Keys: []ed25519.PublicKey{pub},
	}
	h.server.Upgrades = up
	return up
}

func TestUpgradeStatusOfAnotherRelease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		st   appliance.UpdateStatus
		kept bool
	}{
		{appliance.UpdateStatus{State: "succeeded", From: "0.1.0", To: "0.1.1"}, true},
		// Upgraded on from the shell since.
		{appliance.UpdateStatus{State: "succeeded", From: "0.0.9", To: "0.1.0"}, false},
		{appliance.UpdateStatus{State: "failed", From: "0.1.1"}, true},
		{appliance.UpdateStatus{State: "failed", From: "0.1.0"}, false},
		{appliance.UpdateStatus{State: "current", From: "0.1.1"}, true},
	} {
		if got := aboutRelease(&c.st, "0.1.1"); (got != nil) != c.kept {
			t.Errorf("aboutRelease(%+v) = %v, want kept %v", c.st, got, c.kept)
		}
	}
	if aboutRelease(nil, "0.1.1") != nil {
		t.Error("no status kept as one")
	}
}

// The default keeps machines, and a saved choice stays, but minor releases now wait for a click.
func TestUpgradeSettingsDefault(t *testing.T) {
	t.Parallel()
	up := &Upgrades{SettingsPath: filepath.Join(t.TempDir(), "upgrades.json")}
	for _, c := range []struct {
		saved string
		want  release.Policy
	}{
		{"", release.PolicyKeepMachines},
		{`{"policy":"off"}`, release.PolicyOff},
		{`{"policy":"patch"}`, release.PolicyPatch},
		{`{"policy":"minor"}`, release.PolicyPatch},
	} {
		if c.saved != "" {
			if err := os.WriteFile(up.SettingsPath, []byte(c.saved), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if st, err := up.settings(); err != nil || st.Policy != c.want {
			t.Errorf("settings of %q = %+v, %v, want %s", c.saved, st, err, c.want)
		}
	}
}

// A save replaces the file, so a reader never sees half of it: an older name for the same file
// keeps the content it had.
func TestUpgradeSettingsAreWrittenByReplacingTheFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	const old = `{"policy":"patch","hour":4,"timeZone":"UTC"}`
	if err := os.WriteFile(up.SettingsPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	other := up.SettingsPath + ".other"
	if err := os.Link(up.SettingsPath, other); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"keep-machines","hour":5,"timeZone":"UTC"}`), http.StatusOK)
	if kept, err := os.ReadFile(other); err != nil || string(kept) != old { //nolint:gosec // a path the test made
		t.Fatalf("the file was written in place: %q, %v", kept, err)
	}
	if st, err := up.settings(); err != nil || st.Policy != release.PolicyKeepMachines || st.Hour != 5 {
		t.Fatalf("settings = %+v, %v", st, err)
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(up.SettingsPath), ".*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("temporary files left: %v, %v", left, err)
	}
}

func TestUnreadableUpgradeSettingsAreShownNotDefaulted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"pat`), 0o600); err != nil {
		t.Fatal(err)
	}
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/appliance/upgrades", "")
	expect(t, rec, http.StatusOK)
	var v upgradesView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.SettingsError, "cannot be read") || v.Settings.Policy != release.PolicyOff {
		t.Fatalf("view = %s", rec.Body)
	}
	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"patch","hour":4}`), http.StatusOK)
	rec = a.do("GET", "/api/appliance/upgrades", "")
	if strings.Contains(rec.Body.String(), "settingsError") {
		t.Fatalf("still an error after saving again: %s", rec.Body)
	}
}

func TestApplianceUpgrades(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/appliance/upgrades", "")
	expect(t, rec, http.StatusOK)
	var v upgradesView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || !v.Appliance || strings.Join(v.Available, ",") != "0.1.4,0.2.0,0.3.0" || v.Settings.Policy != release.PolicyKeepMachines || v.Rebuilds != "0.1.4" {
		t.Fatalf("view = %s", rec.Body)
	}
	if !v.Checked.Equal(h.clock) || len(v.Steps) != len(appliance.UpdateSteps) {
		t.Fatalf("the view says it checked at %v with steps %v, want %v", v.Checked, v.Steps, h.clock)
	}

	var found notifyFound
	h.server.findHeldRelease(t.Context(), &found)
	if len(found.problems) != 1 || !strings.Contains(found.problems[0].Title, "0.1.4") || !strings.Contains(found.problems[0].Text, "may rebuild") {
		t.Fatalf("the waiting release was not noticed: %+v", found.problems)
	}

	expect(t, a.do("POST", "/api/appliance/upgrades", `{"version":"0.1.0"}`), http.StatusUnprocessableEntity)
	expect(t, a.do("POST", "/api/appliance/upgrades", `{"version":"0.9.0"}`), http.StatusUnprocessableEntity)

	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"major","hour":3}`), http.StatusUnprocessableEntity)
	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"minor","hour":3}`), http.StatusUnprocessableEntity)
	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"patch","hour":24}`), http.StatusUnprocessableEntity)
	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"patch","hour":4,"timeZone":"Mars/Olympus"}`), http.StatusUnprocessableEntity)
	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"patch","hour":4,"timeZone":"Local"}`), http.StatusUnprocessableEntity)
	if rec := a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"patch","hour":4}`); !strings.Contains(rec.Body.String(), `"timeZone":"UTC"`) {
		t.Fatalf("settings = %s", rec.Body)
	}
	expect(t, a.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"patch","hour":4,"timeZone":"Europe/Berlin"}`), http.StatusOK)

	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("GET", "/api/appliance/upgrades", ""), http.StatusForbidden)
	expect(t, d.do("POST", "/api/appliance/upgrades", `{"version":"0.3.0"}`), http.StatusForbidden)
	expect(t, d.do("PUT", "/api/appliance/upgrades/settings", `{"policy":"off","hour":4}`), http.StatusForbidden)
	_ = up
}

// Nobody acts while an upgrade is under way, and everyone is still signed in after it.
func TestUpgradeKeepsSessions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a, other := h.browser(), h.browser()
	a.signIn("admin@pve")
	other.signIn("dev@pve")
	expect(t, a.do("POST", "/api/appliance/upgrades", `{"version":"0.3.0"}`), http.StatusAccepted)
	req, err := os.ReadFile(filepath.Join(string(up.Spool), "requests", "upgrade.json"))
	if err != nil || string(req) != `{"version":"0.3.0"}` {
		t.Fatalf("request = %s, %v", req, err)
	}
	expect(t, a.do("GET", "/api/session", ""), http.StatusUnauthorized)
	expect(t, other.do("GET", "/api/appliance/upgrades", ""), http.StatusUnauthorized)

	// Before the updater says anything, the earlier report is not about this upgrade.
	stale := appliance.UpdateStatus{State: appliance.StateFailed, From: "0.1.0", Time: h.clock.Add(-time.Hour)}
	writeStatus(t, up, &stale)
	anyone := h.browser()
	rec := anyone.do("GET", "/api/upgrade", "")
	expect(t, rec, http.StatusOK)
	if got := rec.Body.String(); !strings.Contains(got, `"state":"updating"`) || !strings.Contains(got, `"to":"0.3.0"`) {
		t.Fatalf("state = %s, want updating to 0.3.0", got)
	}
	anyone.signIn("admin@pve")
	expect(t, anyone.do("GET", "/api/session", ""), http.StatusUnauthorized)

	updating := appliance.UpdateStatus{State: appliance.StateUpdating, From: "0.1.0", Step: appliance.StepDownload, Time: h.clock}
	writeStatus(t, up, &updating)
	if got := anyone.do("GET", "/api/upgrade", "").Body.String(); !strings.Contains(got, appliance.StepDownload) {
		t.Fatalf("state = %s, want the step", got)
	}

	// The updater gave up: the interface is usable again and says it failed.
	failed := appliance.UpdateStatus{State: appliance.StateFailed, From: "0.1.0", Time: h.clock.Add(time.Second)}
	writeStatus(t, up, &failed)
	if got := anyone.do("GET", "/api/upgrade", "").Body.String(); !strings.Contains(got, `"state":"failed"`) {
		t.Fatalf("state = %s, want failed", got)
	}
	expect(t, a.do("GET", "/api/session", ""), http.StatusOK)
	expect(t, other.do("GET", "/api/session", ""), http.StatusOK)
}

// Headlamp lets no session act while an upgrade is under way, as the interface does, and a sign-out
// still holds.
func TestAnUpgradeHoldsHeadlampBackAndTakesSignOuts(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"))
	seen := withHeadlamp(t, h)
	up := withUpgrades(t, h)
	a := h.browser()
	a.signIn("admin@pve")
	writeStatus(t, up, &appliance.UpdateStatus{State: appliance.StateUpdating, From: "0.1.0", Step: appliance.StepDownload, Time: h.clock})

	expect(t, a.headlamp("DELETE", "/clusters/default.one/api/v1/namespaces/default/pods/x"), http.StatusSeeOther)
	if len(*seen) != 0 {
		t.Errorf("Headlamp got %d requests during the upgrade", len(*seen))
	}

	id := a.cookie
	expect(t, a.do("DELETE", "/api/session", ""), http.StatusNoContent)
	writeStatus(t, up, &appliance.UpdateStatus{State: appliance.StateSucceeded, From: "0.1.0", Time: h.clock.Add(time.Second)})
	a.cookie = id
	expect(t, a.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// A failed upgrade says why and what runs now.
func TestUpgradeStateShowsTheFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	writeStatus(t, up, &appliance.UpdateStatus{State: appliance.StateFailed, From: "0.1.0", Step: appliance.StepInstall, Error: "no space left", RolledBack: true, Time: h.clock})
	got := h.browser().do("GET", "/api/upgrade", "").Body.String()
	for _, want := range []string{`"error":"no space left"`, `"rolledBack":true`, `"step":"Install"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("state = %s, want %s", got, want)
		}
	}
}

// An updater that never answers does not lock the interface for good.
func TestUpgradeAskedGivesUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("POST", "/api/appliance/upgrades", `{"version":"0.3.0"}`), http.StatusAccepted)
	if up.state().State != "updating" {
		t.Fatal("not under way right after the request")
	}
	h.clock = h.clock.Add(askedFor)
	if got := up.state(); got.State != "idle" || got.To != "" {
		t.Fatalf("state = %+v, want idle", got)
	}
}

func writeStatus(t *testing.T, up *Upgrades, st *appliance.UpdateStatus) {
	t.Helper()
	raw, err := json.Marshal(st)
	if err == nil {
		err = os.WriteFile(up.Spool.StatusPath(), raw, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplianceUpgradesFromAnOldIndexWithAWarning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	h.clock = h.clock.Add(release.Validity)
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/appliance/upgrades", "")
	expect(t, rec, http.StatusOK)
	var v upgradesView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || len(v.Available) == 0 || v.Error != "" || !strings.Contains(v.Warning, "over 14 days old") {
		t.Fatalf("view = %s", rec.Body)
	}
	expect(t, a.do("POST", "/api/appliance/upgrades", `{"version":"0.3.0"}`), http.StatusAccepted)
}

func TestSetupOutsideTheAppliance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/setup", "")
	expect(t, rec, http.StatusOK)
	if rec.Body.String() != "{\"appliance\":false,\"ready\":true,\"allowed\":false}\n" {
		t.Fatalf("setup = %s", rec.Body)
	}
	expect(t, a.do("POST", "/api/setup", `{"settings":{},"passphrase":""}`), http.StatusNotFound)
	rec = a.do("GET", "/api/appliance/upgrades", "")
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"appliance":false`) {
		t.Fatalf("upgrades off an appliance = %s", rec.Body)
	}
}

func TestSetupNeedsAnAdministrator(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
	d := h.browser()
	d.signIn("dev@pve")
	rec := d.do("GET", "/api/setup", "")
	if rec.Body.String() != "{\"appliance\":true,\"ready\":true,\"allowed\":false}\n" {
		t.Fatalf("setup = %s", rec.Body)
	}
	expect(t, d.do("POST", "/api/setup", `{"settings":{},"passphrase":"correct horse battery staple"}`), http.StatusForbidden)
}

// The module grants SDN.Use on the zone the settings name, so a VNet written as a plain bridge or in
// the wrong zone would get an ACL that Proxmox VE never checks.
func TestSetupHoldsBridgesToTheirZones(t *testing.T) {
	t.Parallel()
	h, a := preflightHarness(t)
	bridges := func(bridge, workload string) string {
		s := strings.Replace(preflightSettings, `"bridge":"vmbr0"`, `"bridge":"`+bridge+`"`, 1)
		return strings.Replace(s, `"workloadBridges":["vmbr0"]`, `"workloadBridges":[`+workload+`]`, 1)
	}
	for name, c := range map[string]struct{ settings, want string }{
		"management VNet as a plain bridge": {bridges("tenants", `"vmbr0"`), "Bridge tenants is in zone evpn. Write it as evpn/tenants."},
		"workload VNet in another zone":     {bridges("vmbr0", `"vmbr0","localnetwork/tenants"`), "Write it as evpn/tenants."},
		"node bridge in a zone":             {bridges("evpn/vmbr0", `"vmbr0"`), "Proxmox VE shows you no VNet vmbr0. A node's own bridge is written as vmbr0."},
		"VNet that is not there":            {bridges("evpn/nosuch", `"vmbr0"`), "Proxmox VE shows you no VNet nosuch."},
		"VLAN on a VLAN zone": {
			strings.Replace(bridges("vlanz/corp", `"vmbr0"`), `"bridge":`, `"vlan":20,"bridge":`, 1),
			"VNet corp is in a VLAN zone and tags already",
		},
	} {
		joined := strings.Join(checkSettings(t, a, c.settings).Errors, "\n")
		if !strings.Contains(joined, c.want) {
			t.Errorf("%s: errors %q, want %q", name, joined, c.want)
		}
		rec := a.do("POST", "/api/setup", strings.TrimSuffix(c.settings, "}")+`,"passphrase":"correct horse battery staple"}`)
		expect(t, rec, http.StatusUnprocessableEntity)
		if !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: apply answered %s, want %q", name, rec.Body, c.want)
		}
	}
	if h.server.Appliance.Current() != nil {
		t.Error("a run started although a bridge was in the wrong zone")
	}
	// VNets in their own zones, on a node that carries them, pass.
	if errs := checkSettings(t, a, bridges("vlanz/corp", `"vmbr0","evpn/tenants"`)).Errors; len(errs) != 0 {
		t.Errorf("errors = %q", errs)
	}
}

// Restores through the guest agent grant Kubehenge a token with VM.GuestAgent.Unrestricted, which
// only who holds it may hand on.
func TestSetupWithEtcdRestoresNeedsTheGuestAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
	a := h.browser()
	a.signIn("admin@pve")
	setUp := func(settings string) *httptest.ResponseRecorder {
		return a.do("POST", "/api/setup", `{"settings":`+settings+`,"passphrase":"correct horse battery staple"}`)
	}
	held := h.accounts.grants["admin@pve"]["/"]
	withoutRestoreRight(h)
	// Past the rights check, the request is refused for its empty settings.
	expect(t, setUp(`{}`), http.StatusUnprocessableEntity)
	expect(t, setUp(`{"etcdRestore":true}`), http.StatusForbidden)
	expect(t, setUp(`{"etcdRestore":false}`), http.StatusUnprocessableEntity)

	for file, content := range map[string]string{"applied.json": `{"etcdRestore":true}`, "settings.json": `{"etcdRestore":true}`} {
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
		writeManagement(t, h.server.Appliance, file, content)
		expect(t, setUp(`{}`), http.StatusForbidden)
	}

	h.accounts.mu.Lock()
	h.accounts.grants["admin@pve"]["/"] = held
	h.accounts.mu.Unlock()
	expect(t, setUp(`{"etcdRestore":true}`), http.StatusUnprocessableEntity)
}

func withoutRestoreRight(h *harness) {
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	held := slices.Clone(h.accounts.grants["admin@pve"]["/"])
	h.accounts.grants["admin@pve"]["/"] = slices.DeleteFunc(held, func(p string) bool { return p == restorePrivilege })
}

func writeManagement(t *testing.T, a *appliance.Appliance, file, content string) {
	t.Helper()
	dir := filepath.Join(a.Dir, "management")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Switching Proxmox VE HA on grants Kubehenge's token Sys.Console on /, and switching it off removes
// the HA objects the controller left, both of which Proxmox VE lets only Sys.Console do.
func TestSetupWithProxmoxHANeedsSysConsole(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
	a := h.browser()
	a.signIn("admin@pve")
	setUp := func(settings string) *httptest.ResponseRecorder {
		return a.do("POST", "/api/setup", `{"settings":`+settings+`,"passphrase":"correct horse battery staple"}`)
	}
	expect(t, setUp(`{}`), http.StatusUnprocessableEntity)
	expect(t, setUp(`{"proxmoxHA":true}`), http.StatusForbidden)

	saved := filepath.Join(h.server.Appliance.Dir, "management")
	if err := os.MkdirAll(saved, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saved, "settings.json"), []byte(`{"proxmoxHA":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, setUp(`{}`), http.StatusForbidden)

	h.accounts.mu.Lock()
	h.accounts.grants["admin@pve"]["/"] = append(h.accounts.grants["admin@pve"]["/"], "Sys.Console")
	h.accounts.mu.Unlock()
	expect(t, setUp(`{}`), http.StatusUnprocessableEntity)

	// Once a run is through, the interface switches to the management cluster, and the clusters
	// leave HA only when a run switched it off, until a release has got through.
	var switched int
	h.server.NewKube = func([]byte) (client.Client, error) { switched++; return h.kube, nil }
	admin := &pve.Ticket{Username: "admin@pve"}
	applied := func(t *testing.T, ticket *pve.Ticket) error {
		t.Helper()
		return h.server.applied(ticket, "")(t.Context(), []byte("kubeconfig"))
	}
	if err := applied(t, admin); err != nil || len(h.accounts.released) != 0 {
		t.Fatalf("with HA on: released %v, %v", h.accounts.released, err)
	}
	for name, content := range map[string]string{"settings.json": `{}`, "ha-release": ""} {
		if err := os.WriteFile(filepath.Join(saved, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := applied(t, &pve.Ticket{Username: "nobody@pve"}); err == nil {
		t.Error("a release Proxmox VE refuses reads as done")
	}
	for range 2 {
		if err := applied(t, admin); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.accounts.released; switched != 4 || len(got) != 1 || got[0] != "Kubehenge cluster kubehenge/" {
		t.Errorf("switched %d times, released %v", switched, got)
	}
}

func TestSetupTellsAdministratorsAboutBackups(t *testing.T) {
	t.Parallel()
	for vmid, want := range map[int]string{0: "", 150: `"backup":true`, 151: `"backup":false`} {
		h := newHarness(t)
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
		h.server.ApplianceVMID = vmid
		a := h.browser()
		a.signIn("admin@pve")
		rec := a.do("GET", "/api/setup", "")
		if got := rec.Body.String(); want == "" && strings.Contains(got, "backup") || !strings.Contains(got, want) {
			t.Errorf("guest %d: setup = %s", vmid, got)
		}
		// The page asks every few seconds during a run. The backup jobs are read once a while.
		if got := a.do("GET", "/api/setup", "").Body.String(); !strings.Contains(got, want) || vmid != 0 && h.accounts.backupChecks != 1 {
			t.Errorf("guest %d: asked again: setup = %s after %d checks", vmid, got, h.accounts.backupChecks)
		}
		d := h.browser()
		d.signIn("dev@pve")
		if rec := d.do("GET", "/api/setup", ""); strings.Contains(rec.Body.String(), "backup") {
			t.Errorf("guest %d: told someone who may not set up: %s", vmid, rec.Body)
		}
	}
}

// A restore to another ID or a clone leaves the installed ID behind. The appliance's MAC finds
// its guest again, or tells that the user sees none.
func TestSetupFindsTheApplianceByItsMAC(t *testing.T) {
	t.Parallel()
	for mac, want := range map[string]string{"bc:24:11:00:01:50": `"backup":true`, "bc:24:11:00:01:99": ""} {
		h := newHarness(t)
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
		h.server.ApplianceVMID, h.server.ApplianceMACs = 105, []string{mac}
		a := h.browser()
		a.signIn("admin@pve")
		for range 2 {
			got := a.do("GET", "/api/setup", "").Body.String()
			if want == "" && (strings.Contains(got, "applianceVMID") || strings.Contains(got, "backup")) ||
				want != "" && (!strings.Contains(got, `"applianceVMID":150`) || !strings.Contains(got, want)) {
				t.Errorf("MAC %s: setup = %s", mac, got)
			}
		}
		if h.accounts.applianceLookups != 1 {
			t.Errorf("MAC %s: looked for the appliance %d times, want once", mac, h.accounts.applianceLookups)
		}
	}
}

// An appliance upgraded from the interface alone is told its network cards by the configuration of
// its guest that the setup reads, and one whose guest the user does not see keeps what it holds.
func TestSetupRecordsTheAppliancesNetwork(t *testing.T) {
	t.Parallel()
	for mac, want := range map[string]string{
		"bc:24:11:00:01:50": "net0: name=eth0,bridge=vmbr1,hwaddr=BC:24:11:00:01:50,ip=dhcp,tag=30,type=veth\nnet1: name=eth1,bridge=vmbr0,hwaddr=BC:24:11:00:01:51,ip=dhcp,type=veth\n",
		"bc:24:11:00:01:99": "net0: name=eth0,bridge=vmbr7\n",
	} {
		h := newHarness(t)
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
		if err := os.WriteFile(filepath.Join(h.server.Appliance.Dir, appliance.NetworkFile), []byte("net0: name=eth0,bridge=vmbr7\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.server.ApplianceVMID, h.server.ApplianceMACs = 105, []string{mac}
		a := h.browser()
		a.signIn("admin@pve")
		a.do("GET", "/api/setup", "")
		got, err := os.ReadFile(filepath.Join(h.server.Appliance.Dir, appliance.NetworkFile))
		if err != nil || string(got) != want {
			t.Errorf("MAC %s: the appliance's network is %q, %v, want %q", mac, got, err, want)
		}
	}
}

// A DHCP lease that changed leaves the certificate for the old address. Reached by a name the
// certificate is for, the appliance still serves without a warning, so nothing is said.
func TestSetupTellsAdministratorsWhenTheAddressMoved(t *testing.T) {
	t.Parallel()
	old, moved := netip.MustParseAddr("192.0.2.40"), netip.MustParseAddr("192.0.2.41")
	for _, tc := range []struct {
		name, host string
		own        []netip.Addr
		want       string
	}{
		{"moved, reached by its new address", "192.0.2.41", []netip.Addr{moved}, `"addressMoved":{"from":["192.0.2.40"],"to":["192.0.2.41"]}`},
		{"moved, reached by its name", "kubehenge.example.org:443", []netip.Addr{moved}, ""},
		{"still there", "192.0.2.40", []netip.Addr{old, moved}, ""},
	} {
		h := newHarness(t)
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
		h.serveCertificate(h.clock.AddDate(2, 0, 0), []string{"kubehenge", "kubehenge.example.org"}, old.String())
		h.server.OwnAddresses = func() []netip.Addr { return tc.own }
		a := h.browser()
		a.signIn("admin@pve")
		a.host = tc.host
		got := a.do("GET", "/api/setup", "").Body.String()
		if tc.want == "" && strings.Contains(got, "addressMoved") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: setup = %s", tc.name, got)
		}
	}
}

// A root disk fills over the years with OpenTofu's plugins and logs, and an upgrade needs room for
// three copies of the software. From 80 % in use, administrators are told to grow it.
func TestSetupTellsAdministratorsWhenTheDiskFillsUp(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	for _, tc := range []struct {
		name       string
		used, free uint64
		err        error
		want       string
	}{
		{"nearly full", 7000 * mib, 1192 * mib, nil, `"diskFull":{"usedPercent":86,"freeMiB":1192}`},
		{"at the mark", 80 * mib, 20 * mib, nil, `"diskFull":{"usedPercent":80,"freeMiB":20}`},
		{"79.01 %, rounded up as df does", 7901 * mib, 2099 * mib, nil, `"diskFull":{"usedPercent":80,"freeMiB":2099}`},
		{"78.99 %", 7899 * mib, 2101 * mib, nil, ""},
		{"room enough", 2000 * mib, 6000 * mib, nil, ""},
		{"not known", 0, 0, errors.New("statfs: not supported"), ""},
		{"an empty file system", 0, 0, nil, ""},
	} {
		h := newHarness(t)
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
		h.server.DiskUse = func() (uint64, uint64, error) { return tc.used, tc.free, tc.err }
		a := h.browser()
		a.signIn("admin@pve")
		got := a.do("GET", "/api/setup", "").Body.String()
		if tc.want == "" && strings.Contains(got, "diskFull") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: setup = %s", tc.name, got)
		}
		a.signIn("dev@pve")
		if got := a.do("GET", "/api/setup", "").Body.String(); strings.Contains(got, "diskFull") {
			t.Errorf("%s: a user who may not set up sees the disk: %s", tc.name, got)
		}
	}
}

func TestSetupTellsAdministratorsWhenTheCertificateRunsOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
	h.server.ApplianceVMID = 150
	h.serveCertificate(time.Date(2028, 1, 16, 20, 17, 48, 0, time.UTC), []string{"kubehenge"})
	a := h.browser()
	a.signIn("admin@pve")
	if got := a.do("GET", "/api/setup", "").Body.String(); !strings.Contains(got, `"certificateExpires":"2028-01-16T20:17:48Z","applianceVMID":150`) {
		t.Errorf("setup = %s", got)
	}
	d := h.browser()
	d.signIn("dev@pve")
	if got := d.do("GET", "/api/setup", "").Body.String(); strings.Contains(got, "certificate") || strings.Contains(got, "applianceVMID") {
		t.Errorf("told someone who may not set up: %s", got)
	}
}

func TestSetupTellsAdministratorsTheAPICertificateGoesUnverified(t *testing.T) {
	t.Parallel()
	for _, insecure := range []bool{false, true} {
		h := newHarness(t)
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
		h.server.ProxmoxInsecure = insecure
		a := h.browser()
		a.signIn("admin@pve")
		if got := a.do("GET", "/api/setup", "").Body.String(); strings.Contains(got, `"proxmoxInsecure":true`) != insecure {
			t.Errorf("insecure %v: setup = %s", insecure, got)
		}
		d := h.browser()
		d.signIn("dev@pve")
		if got := d.do("GET", "/api/setup", "").Body.String(); strings.Contains(got, "proxmoxInsecure") {
			t.Errorf("told someone who may not set up: %s", got)
		}
	}
}

func TestRemoveNeedsNoClustersLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"))
	h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("POST", "/api/setup/remove", `{"passphrase":"correct horse battery staple","confirm":"yes"}`), http.StatusUnprocessableEntity)
	rec := a.do("POST", "/api/setup/remove", `{"passphrase":"correct horse battery staple","confirm":"remove"}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "delete the 1 clusters first") {
		t.Fatalf("refusal = %s", rec.Body)
	}
	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("POST", "/api/setup/remove", `{"passphrase":"correct horse battery staple","confirm":"remove"}`), http.StatusForbidden)
}

// While a job holds the appliance, setup and removal are refused as conflicts, before the removal
// asks a management cluster that may be going.
func TestSetupAndRemovalWaitForTheRunningJob(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"))
	withTemplates(t, h)
	built := make(chan struct{})
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
		<-built
		return 9010, nil
	}
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("POST", "/api/templates", `{"distribution":"rke2","node":"pve1","storage":"ceph","importStorage":"local"}`), http.StatusAccepted)
	// The build ends, and records itself in the appliance's folder, before the test's folder goes.
	defer func() {
		close(built)
		templateBuildEnded(h.server.Appliance)
	}()
	rec := a.do("POST", "/api/setup/remove", `{"passphrase":"correct horse battery staple","confirm":"remove"}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), appliance.ErrTemplateBusy.Error()) {
		t.Errorf("removal refused with %s", rec.Body)
	}
	settings := `{"nodes":["pve1"],"imageDatastore":"local","vmDatastore":"local-lvm","bridge":"vmbr0","nodeAddresses":["10.0.0.11/24"],` +
		`"apiAddress":"10.0.0.10","gateway":"10.0.0.1","dnsServers":["10.0.0.1"],"workloadDatastores":["local-lvm"],"workloadBridges":["vmbr0"],"bootstrapDatastore":"local"}`
	rec = a.do("POST", "/api/setup", `{"passphrase":"correct horse battery staple","settings":`+settings+`}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), appliance.ErrTemplateBusy.Error()) {
		t.Errorf("setup refused with %s", rec.Body)
	}
}

func TestAutomaticUpgradeIsDueOnceADayAtItsHour(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	h.clock = time.Date(2026, 10, 14, 4, 0, 0, 0, time.UTC)
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"off","hour":4}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := up.due(false); ok {
		t.Fatal("due with the policy off")
	}
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"patch","hour":4}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := up.due(true); ok {
		t.Fatal("due during an apply")
	}
	req, ok := up.due(false)
	if !ok || req.Policy != release.PolicyPatch {
		t.Fatalf("not due at its hour: %+v", req)
	}
	h.clock = h.clock.Add(30 * time.Minute)
	if _, ok := up.due(false); ok {
		t.Fatal("due twice in one day")
	}
	// An upgrade restarts the interface. The new one remembers the check.
	restarted := &Upgrades{SettingsPath: up.SettingsPath, Now: up.Now}
	if _, ok := restarted.due(false); ok {
		t.Fatal("due again after a restart")
	}
	h.clock = h.clock.Add(2 * time.Hour)
	if _, ok := up.due(false); ok {
		t.Fatal("due outside its hour")
	}
	h.clock = time.Date(2026, 10, 15, 4, 5, 0, 0, time.UTC)
	if _, ok := up.due(false); !ok {
		t.Fatal("not due the next day")
	}
}

func TestAnIndexThatHangsHoldsNobodyUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	good := up.Index
	asked, answer := make(chan struct{}, 8), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-answer
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	up.Index, up.shownWait = srv.URL+"/index.json", time.Millisecond
	a := h.browser()
	a.signIn("admin@pve")
	// Each answers while the server still holds the first fetch.
	for range 2 {
		if ix, problem := up.index(context.Background(), shownIndexAge); ix != nil || problem != "" {
			t.Fatalf("while the first fetch is under way: %v, %q", ix, problem)
		}
	}
	if st := up.state(); st.State != stateIdle {
		t.Errorf("state = %+v", st)
	}
	rec := a.do("GET", "/api/appliance/upgrades", "")
	if body := rec.Body.String(); !strings.Contains(body, `"checking":true`) || strings.Contains(body, `"error"`) {
		t.Errorf("while the first fetch is under way: %s", body)
	}
	close(answer)
	up.shownWait = time.Minute
	_, failure := up.index(context.Background(), shownIndexAge)
	if _, problem := up.index(context.Background(), shownIndexAge); !strings.Contains(problem, "404") || problem != failure || len(asked) != 1 {
		t.Errorf("after the failure: %q then %q, fetched %d times", failure, problem, len(asked))
	}
	// The index is back, and Check again, a moment later, asks it.
	up.Index, h.clock = good, h.clock.Add(10*time.Second)
	if rec = a.do("GET", "/api/appliance/upgrades", ""); !strings.Contains(rec.Body.String(), `"0.3.0"`) || strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("once the index is back: %s", rec.Body)
	}
}

func TestAnIndexNotYetReadResolvesNoHeldRelease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	answer := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-answer }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(answer) })
	up.Index, up.shownWait = srv.URL+"/index.json", time.Millisecond

	st := notifyState{Problems: map[string]*notifyProblem{
		notifyUpgradeRebuildsKey: {Notice: notify.Notice{Key: notifyUpgradeRebuildsKey}, Told: true},
	}}
	found := notifyFound{read: map[string]bool{"": true}}
	h.server.findHeldRelease(t.Context(), &found)
	if tell := st.step(h.clock, &found); len(tell) != 0 || st.Problems[notifyUpgradeRebuildsKey] == nil {
		t.Errorf("told %+v, kept %v", tell, st.Problems)
	}
}

func TestUpgradeHourStartsInTheSiteTimeZone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	up.SiteZone = func() string { return "Asia/Tokyo" }
	h.clock = time.Date(2026, 10, 14, 18, 10, 0, 0, time.UTC)
	a := h.browser()
	a.signIn("admin@pve")
	if rec := a.do("GET", "/api/appliance/upgrades", ""); !strings.Contains(rec.Body.String(), `"timeZone":"Asia/Tokyo"`) {
		t.Fatalf("upgrades = %s", rec.Body)
	}
	if _, ok := up.due(false); !ok {
		t.Fatal("not due at 03:10 in Tokyo")
	}
}

func TestALastRunAheadOfTheClockDoesNotCount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	h.clock = time.Date(2027, 10, 14, 3, 0, 0, 0, time.UTC)
	if _, ok := up.due(false); !ok {
		t.Fatal("not due at its hour")
	}
	up.managementStarted()
	h.clock = time.Date(2026, 10, 14, 3, 0, 0, 0, time.UTC)
	if _, ok := up.due(false); !ok {
		t.Error("the appliance's upgrade waits for the clock to catch up")
	}
	if !up.managementDue(false) {
		t.Error("the management cluster's upgrade waits for the clock to catch up")
	}
}

// The interface sleeps until the chosen hour rather than looking every minute of the day.
func TestAutomaticUpgradeSleepsUntilItsHour(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"off","hour":3,"timeZone":"UTC"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, on := up.untilHour(h.clock, false); on {
		t.Fatal("waiting for an hour with the policy off")
	}
	if wait, on := up.untilHour(h.clock, true); !on || wait != 18*time.Hour {
		t.Fatalf("with the management cluster's automatic upgrades on: %s, %v", wait, on)
	}
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"patch","hour":3,"timeZone":"Europe/Berlin"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	for now, want := range map[time.Time]time.Duration{
		time.Date(2026, 10, 14, 1, 30, 0, 0, berlin):   90 * time.Minute,
		time.Date(2026, 10, 14, 3, 20, 0, 0, berlin):   0,
		time.Date(2026, 10, 14, 5, 0, 0, 0, berlin):    22 * time.Hour,
		time.Date(2026, 10, 24, 23, 0, 0, 0, berlin):   5 * time.Hour, // summer time ends at 03:00 on the 25th
		time.Date(2026, 10, 14, 23, 0, 0, 0, time.UTC): 2 * time.Hour,
	} {
		if got, on := up.untilHour(now, false); !on || got != want {
			t.Errorf("at %s: %s, want %s", now, got, want)
		}
	}
}

// The hour is the one in the chosen time zone, whatever the appliance's clock says.
func TestAutomaticUpgradeHourIsInItsTimeZone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"patch","hour":4,"timeZone":"Asia/Tokyo"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.clock = time.Date(2026, 10, 14, 4, 0, 0, 0, time.UTC)
	if _, ok := up.due(false); ok {
		t.Fatal("due at 04:00 UTC, which is 13:00 in Tokyo")
	}
	h.clock = time.Date(2026, 10, 14, 19, 10, 0, 0, time.UTC)
	if _, ok := up.due(false); !ok {
		t.Fatal("not due at 04:10 in Tokyo")
	}
}
