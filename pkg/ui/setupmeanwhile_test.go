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
