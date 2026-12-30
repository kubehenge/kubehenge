package ui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

func TestAnAssistantReadsActivityByThePagesRule(t *testing.T) {
	t.Parallel()
	h, _ := healthHarness(t)
	a := askingOn(t, h, assist.Approval)
	h.accounts.grants["auditor@pve"] = map[string][]string{"/": {"Sys.Audit"}}
	h.accounts.passwords["auditor@pve"] = "secret"
	h.server.Log = withActivity(h.server.Log, h.server.activityLog)
	h.server.Log.InfoContext(withChangedValues(t.Context(), changedValuesOf{line: "proxy old.example to new.example", changes: []valueChange{{Is: "long"}}}),
		"changed cluster", "user", "admin@pve", "cluster", "default/one", detailSettings, "proxy")
	auditor, _, err := h.server.grants.Add(t.Context(), &assist.NewGrant{
		Person: "auditor@pve", Name: "laptop", Made: assist.ByKey, PVEToken: "auditor@pve!assistant=secret", Ends: h.clock.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		g      assist.Grant
		values bool
	}{{a.grant, true}, {auditor, false}} {
		status, raw, err := mcpEndpoint{h.server}.Read(t.Context(), &c.g, http.MethodGet, "/api/activity", nil)
		if err != nil || status != http.StatusOK || !strings.Contains(string(raw), "proxy") || strings.Contains(string(raw), "new.example") != c.values {
			t.Errorf("%s: %d %s %v", c.g.Person, status, raw, err)
		}
	}
}
