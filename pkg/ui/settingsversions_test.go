package ui

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
)

func versionOf(t *testing.T, b *browser, path string) string {
	t.Helper()
	var view struct {
		SettingsStamp string `json:"settingsStamp"`
	}
	decodeDemo(t, b.do("GET", path, ""), &view)
	if view.SettingsStamp == "" {
		t.Fatalf("%s carries no version", path)
	}
	return view.SettingsStamp
}

func saveByVersion(t *testing.T, b *browser, read, save, first, second string) {
	t.Helper()
	before := versionOf(t, b, read)
	b.settingsStamp = before
	expect(t, b.do("PUT", save, first), http.StatusOK)
	if versionOf(t, b, read) == before {
		t.Errorf("%s: the version did not change with the saved settings", read)
	}
	rec := b.do("PUT", save, second)
	expect(t, rec, http.StatusPreconditionFailed)
	if !strings.Contains(rec.Body.String(), "settings changed meanwhile. Reload and try again") {
		t.Errorf("%s: the refusal = %s", save, rec.Body)
	}
	b.settingsStamp = versionOf(t, b, read)
	expect(t, b.do("PUT", save, second), http.StatusOK)
	b.settingsStamp = ""
	expect(t, b.do("PUT", save, first), http.StatusOK)
}

func TestUpgradeSettingsRefuseAStaleSave(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	saveByVersion(t, b, "/api/appliance/upgrades", "/api/appliance/upgrades/settings",
		`{"policy":"patch","hour":4,"timeZone":"UTC"}`, `{"policy":"off","hour":4,"timeZone":"UTC"}`)
}

func TestManagementBackupSettingsRefuseAStaleSave(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	managementWithTarget(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	save := func(keep string) string {
		return `{"target":"minio","everyHours":6,"keep":` + keep + `,"accessKeyID":"AKID","secretAccessKey":"secret","passphrase":"` + statePassphrase + `"}`
	}
	saveByVersion(t, b, "/api/appliance/etcd-backups", "/api/appliance/etcd-backups", save("3"), save("4"))
}

func TestAnApprovalKeepsWhatAnotherChangedMeanwhile(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		other   func(*appliance.Settings)
		state   assist.RequestState
		outcome string
		search  []string
		times   []string
	}{
		"another field": {
			other:  func(s *appliance.Settings) { s.TimeServers = []string{"ntp.example.org"} },
			state:  assist.Done,
			search: []string{"asked.example"},
			times:  []string{"ntp.example.org"},
		},
		"the same field": {
			other:   func(s *appliance.Settings) { s.SearchDomains = []string{"other.example"} },
			state:   assist.Outdated,
			outcome: "searchDomains changed meanwhile",
			search:  []string{"other.example"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newAsking(t, assist.Approval, "change_management_cluster")
			m := withManagementCluster(t, a.harness)
			asked := m.SavedSettings().Redacted()
			asked.SearchDomains = []string{"asked.example"}
			q := a.ask(t, "change_management_cluster", &assist.Args{Body: marshalled(t, asked)})

			other := m.SavedSettings()
			c.other(other)
			raw, err := json.Marshal(map[string]any{"settings": other, "passphrase": statePassphrase})
			if err != nil {
				t.Fatal(err)
			}
			expect(t, a.admin.do("POST", "/api/setup", string(raw)), http.StatusAccepted)
			jobEnded(t, m)

			expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusOK)
			got, err := a.server.grants.Request(t.Context(), q.ID)
			if err != nil || got.State != c.state || !strings.Contains(got.Outcome, c.outcome) {
				t.Fatalf("%s %q %q %v", got.State, got.Outcome, got.Held, err)
			}
			jobEnded(t, m)
			saved := m.SavedSettings()
			if !slices.Equal(saved.SearchDomains, c.search) || !slices.Equal(saved.TimeServers, c.times) {
				t.Errorf("saved search domains %q and time servers %q", saved.SearchDomains, saved.TimeServers)
			}
		})
	}
}
