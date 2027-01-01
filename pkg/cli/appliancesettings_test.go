package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func TestPrintSettingsWarnsOfAMirrorBehindTheProxy(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	s := &appliance.Settings{
		Proxy:         &appliance.Proxy{URL: "http://proxy.example.org:3128"},
		ReleaseMirror: &appliance.ReleaseMirror{URL: "https://10.1.1.1/releases"},
	}
	if err := printSettings(cmd, s, &setupView{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Warning: ") || !strings.Contains(out.String(), "10.1.1.1") {
		t.Errorf("no warning in\n%s", out.String())
	}
}

func TestApplianceSettingsSayWhatEtcdRestoresRun(t *testing.T) {
	t.Parallel()
	off := false
	for want, c := range map[string]struct {
		set  *bool
		view setupView
	}{
		"On":                          {},
		"Off":                         {set: &off},
		"Off, on with the next apply": {view: setupView{EtcdRestoreOff: true}},
		"Off, needs VM.GuestAgent.Unrestricted on /": {view: setupView{EtcdRestoreOff: true, EtcdRestoreLeftOff: true}},
	} {
		if got := restoresSummary(&appliance.Settings{EtcdRestore: c.set}, &c.view); got != want {
			t.Errorf("restoresSummary = %q, want %q", got, want)
		}
	}
}

func field(m map[string]any, name string) string {
	s, ok := m[name].(string)
	if !ok {
		return ""
	}
	return s
}

func savedBody(f *fakeInterface) map[string]any {
	settings, ok := f.bodies["POST /api/setup"]["settings"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return settings
}

func TestApplianceSettingsShowAndChangeTheSiteDefaults(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "settings")...)
	if err != nil || !strings.Contains(out, "Placement\n  Time zone") || !strings.Contains(out, "VM ID range") || !strings.Contains(out, "Nodes' boot logs") || !strings.Contains(out, "Backup targets") {
		t.Errorf("show: %v\n%q", err, out)
	}
	pem := "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----"
	out, err = f.run(f.args("admin@pve", "settings", "set", "--site-ca-file", writeTemp(t, pem), "--passphrase-file", writeTemp(t, "right"))...)
	if err != nil || !strings.Contains(out, "Applying the settings") {
		t.Fatalf("set: %v\n%s", err, out)
	}
	settings := savedBody(f)
	if !strings.HasPrefix(field(settings, "siteCA"), pem) || field(settings, "timeZone") != "Europe/Zurich" || field(settings, "bridge") != "vmbr0" || field(f.bodies["POST /api/setup"], "passphrase") != "right" {
		t.Errorf("set sent %v, want the site CA added to the saved settings", f.bodies["POST /api/setup"])
	}
}

func TestApplianceSettingsRefuseWhatTheInterfaceRefuses(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "settings", "set")...); err == nil || !strings.Contains(err.Error(), "give a setting to change") {
		t.Errorf("nothing to set: %v", err)
	}
	if _, err := f.run(f.args("admin@pve", "settings", "set", "--time-zone", "Mars/Base")...); err == nil || !strings.Contains(err.Error(), "not an IANA time zone") {
		t.Errorf("a bad time zone: %v", err)
	}
	if _, err := f.run(f.args("admin@pve", "settings", "set", "--time-zone", "")...); err != nil {
		t.Errorf("clearing the time zone: %v", err)
	}
	if got := field(savedBody(f), "timeZone"); got != "" {
		t.Errorf("the cleared time zone was sent as %q", got)
	}
}

func TestApplianceSettingsSetNamesTheFaultsOfTheSiteCAChain(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	pem := "-----BEGIN CERTIFICATE-----\nUNCHAINED\n-----END CERTIFICATE-----"
	_, err := f.run(f.args("admin@pve", "settings", "set", "--site-ca-file", writeTemp(t, pem), "--passphrase-file", writeTemp(t, "right"))...)
	if err == nil || !strings.Contains(err.Error(), "Site CA: host.example: no chain from the certificate") || !strings.Contains(err.Error(), "CN=Inspect Intermediate") {
		t.Errorf("a Site CA whose chain the interface refuses: %v", err)
	}
	if _, sent := savedBody(f)["siteBundle"]; sent {
		t.Errorf("the settings carried the earlier bundle: %v", savedBody(f)["siteBundle"])
	}
}

func TestApplianceSettingsSetAddsTheRootsTheHostsPresentOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	pem := "-----BEGIN CERTIFICATE-----\nUNROOTED\n-----END CERTIFICATE-----\n"
	args := f.args("admin@pve", "settings", "set", "--site-ca-file", writeTemp(t, pem), "--passphrase-file", writeTemp(t, "right"))
	_, err := f.run(args...)
	if err == nil || !strings.Contains(err.Error(), "Chain ends at") || !strings.Contains(err.Error(), `Give --add-missing-roots to add "Inspect Root"`) {
		t.Errorf("a refusal over a presented root: %v", err)
	}
	out, err := f.run(append(args, "--add-missing-roots")...)
	if err != nil {
		t.Fatal(err)
	}
	if want := pem + "-----BEGIN CERTIFICATE-----\nPRESENTED\n-----END CERTIFICATE-----\n"; field(savedBody(f), "siteCA") != want {
		t.Errorf("the site CA was sent as %q, want %q", field(savedBody(f), "siteCA"), want)
	}
	if !strings.Contains(out, `Added "Inspect Root" to the site CA`) || !strings.Contains(out, "Applying the settings") {
		t.Errorf("the command printed %q", out)
	}
	if _, sent := savedBody(f)["siteBundle"]; sent {
		t.Errorf("the settings carried a bundle: %v", savedBody(f)["siteBundle"])
	}
}

func TestApplianceSettingsSetAndClearTheVMIDRange(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "settings", "set", "--vm-id-range", "10000-10999")...); err != nil {
		t.Fatal(err)
	}
	if got, ok := savedBody(f)["workloadVMIDRange"].(map[string]any); !ok || got["start"] != float64(10000) || got["end"] != float64(10999) {
		t.Errorf("the range was sent as %v", savedBody(f)["workloadVMIDRange"])
	}
	if _, err := f.run(f.args("admin@pve", "settings", "set", "--vm-id-range", "2000-1000")...); err == nil || !strings.Contains(err.Error(), "starts above its end") {
		t.Errorf("an inverted range: %v", err)
	}
	if _, err := f.run(f.args("admin@pve", "settings", "set", "--vm-id-range", "", "--proxmox-ha")...); err != nil {
		t.Fatal(err)
	}
	if _, ok := savedBody(f)["workloadVMIDRange"]; ok {
		t.Errorf("the cleared range was sent as %v", savedBody(f)["workloadVMIDRange"])
	}
}

func TestApplianceSettingsSetWithNothingChangedStillApplies(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "settings", "set", "--time-zone", "Europe/Zurich")...)
	if err != nil || !strings.Contains(out, "Applying the settings") || f.bodies["POST /api/setup"] == nil {
		t.Errorf("set = %q, %v, sent %v", out, err, f.bodies["POST /api/setup"])
	}
}

func TestApplianceSettingsSetListsAndSwitches(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "settings", "set", "--search-domains", "a.example,b.example", "--mtu", "1400", "--proxmox-ha", "--node-boot-logs=false")...); err != nil {
		t.Fatal(err)
	}
	got := savedBody(f)
	ha, haSet := got["proxmoxHA"].(bool)
	logs, logsSet := got["nodeBootLogs"].(bool)
	if d, ok := got["searchDomains"].([]any); !ok || len(d) != 2 || got["mtu"] != float64(1400) || !haSet || !ha || !logsSet || logs {
		t.Errorf("sent %v", got)
	}
}

func TestApplianceNotificationTargetsListSetAndDelete(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "notifications", "list")...)
	if err != nil || !strings.Contains(out, "ntfy") || !strings.Contains(out, "set by admin@pve") || !strings.Contains(out, "not set") {
		t.Errorf("list: %v\n%s", err, out)
	}
	if _, err = f.run("appliance", "notifications", "set", "email", "--server", "mail:25", "--from", "a@x.example", "--to", "b@x.example", "--password-file", writeTemp(t, "pw\n"), "--unencrypted"); err != nil {
		t.Fatal(err)
	}
	vals, ok := f.bodies["PUT /api/credentials/notify-email"]["values"].(map[string]any)
	if !ok {
		t.Fatal("no values were sent")
	}
	if vals["server"] != "mail:25" || vals["password"] != "pw" || vals["token"] != nil || vals["unencrypted"] != "true" || len(vals) != 5 {
		t.Errorf("sent %v", vals)
	}
	if out, err = f.run("appliance", "notifications", "delete", "webhook"); err != nil || !strings.Contains(out, "deleted") {
		t.Errorf("delete: %v %s", err, out)
	}
	if _, err = f.run("appliance", "notifications", "set", "pager"); err == nil {
		t.Error("an unknown target was accepted")
	}
}

func TestApplianceSettingsReadAgainWhenTheSettingsChangedMeanwhile(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.busy = `["team-a/web"]`
	file, err := f.run(f.args("admin@pve", "settings", "get")...)
	if err != nil {
		t.Fatal(err)
	}
	var out string
	for _, command := range [][]string{
		{"appliance", "settings", "set", "--mtu", "1400", "--no-wait"},
		{"appliance", "settings", "apply", "-f", writeTemp(t, file), "--no-wait"},
	} {
		f.moved, f.stamps = 1, nil
		if out, err = f.run(command...); err != nil || len(f.stamps) != 2 || f.stamps[0] == "" || f.stamps[0] == f.stamps[1] {
			t.Errorf("%v: %v, sent the stamps %q, want a second send with the stamp read again", command, err, f.stamps)
		}
		if n := strings.Count(out, "clusters are busy"); n != 1 {
			t.Errorf("%v: warned %d times about busy clusters:\n%s", command, n, out)
		}
		f.moved, f.stamps = 2, nil
		if _, err = f.run(command...); !errors.Is(err, errSettingsChanged) || len(f.stamps) != 2 {
			t.Errorf("%v: %v after %d sends, want to give up after two", command, err, len(f.stamps))
		}
	}
}

func TestPrintSettingsSaysWhenTheyWereSavedAndNotApplied(t *testing.T) {
	t.Parallel()
	for want, view := range map[bool]setupView{true: {SettingsUnapplied: true}, false: {}} {
		cmd := &cobra.Command{}
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := printSettings(cmd, &appliance.Settings{}, &view); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "Saved, not applied"); got != want {
			t.Errorf("unapplied %v, printed\n%s", view.SettingsUnapplied, out.String())
		}
	}
}

func TestApplianceSettingsGetAndApplyRoundTrip(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "settings", "get")...)
	if err != nil || !strings.Contains(out, "passwordSet: true") || strings.Contains(out, "password:") {
		t.Fatalf("get: %v\n%s", err, out)
	}
	asJSON, err := f.run("appliance", "settings", "get", "--output", "json")
	if err != nil || !strings.Contains(asJSON, `"passwordSet":true`) {
		t.Fatalf("get json: %v\n%s", err, asJSON)
	}
	for _, text := range []string{out, asJSON} {
		got, applyErr := f.run("appliance", "settings", "apply", "-f", writeTemp(t, text), "--dry-run")
		if applyErr != nil || !strings.Contains(got, "No changes") {
			t.Fatalf("dry run unchanged: %v\n%s", applyErr, got)
		}
	}
	if sent := f.bodies["POST /api/setup"]; sent != nil {
		t.Fatalf("an unchanged file sent %v", sent)
	}
	if got, applyErr := f.run("appliance", "settings", "apply", "-f", writeTemp(t, out)); applyErr != nil || !strings.Contains(got, "Applying the settings") || f.bodies["POST /api/setup"] == nil {
		t.Fatalf("apply unchanged: %v\n%s", applyErr, got)
	}
	delete(f.bodies, "POST /api/setup")
	changed := strings.Replace(out, "p.example", "q.example", 1)
	dry, err := f.run("appliance", "settings", "apply", "-f", writeTemp(t, changed), "--dry-run")
	if err != nil || !strings.Contains(dry, "proxy.url:") || !strings.Contains(dry, "q.example") {
		t.Fatalf("dry run: %v\n%s", err, dry)
	}
	if sent := f.bodies["POST /api/setup"]; sent != nil {
		t.Fatalf("--dry-run sent %v", sent)
	}
	if _, err = f.run("appliance", "settings", "apply", "-f", writeTemp(t, changed)); err != nil {
		t.Fatal(err)
	}
	proxy, ok := savedBody(f)["proxy"].(map[string]any)
	if !ok || proxy["url"] != "http://q.example:3128" || proxy["user"] != "u" || proxy["password"] != nil {
		t.Errorf("the proxy was sent as %v, want the new address with the password still masked", savedBody(f)["proxy"])
	}
	got, err := f.run("appliance", "settings", "apply", "-f", writeTemp(t, "clusterDatastoreAllocate: true\n"+out))
	if _, sent := savedBody(f)["clusterDatastoreAllocate"]; err != nil || sent {
		t.Errorf("a file saved on 0.7.0: %v, key sent %v\n%s", err, sent, got)
	}
	if _, err = f.run("appliance", "settings", "apply", "-f", writeTemp(t, "nonsense: 1\n")); err == nil {
		t.Error("a field the settings lack was accepted")
	}
}
