package ui

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

func TestRemovalRemovesAssistantsAndNamesTheTokensItMayNotDelete(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock = time.Now()
	a := withManagementCluster(t, h)
	store, err := assist.NewStore(a.Dir, grantCounter{h.server})
	if err != nil {
		t.Fatal(err)
	}
	h.server.grants = store
	for person, token := range map[string]string{
		"admin@pve":  "admin@pve!kubehenge-mcp-a=s",
		"dev@pve":    "dev@pve!kubehenge-mcp-b=s",
		"viewer@pve": "viewer@pve!ci=s",
	} {
		if _, _, err := store.Add(t.Context(), &assist.NewGrant{Person: person, Name: "x", Made: assist.ByKey, PVEToken: token}); err != nil {
			t.Fatal(err)
		}
	}
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("POST", "/api/setup/remove", `{"passphrase":"`+statePassphrase+`","confirm":"remove"}`), http.StatusAccepted)
	j := jobEnded(t, a)
	if j.State != "succeeded" {
		t.Fatalf("removal = %+v", j)
	}
	if grants, err := store.Grants(t.Context()); err != nil || len(grants) != 0 {
		t.Errorf("grants = %v, %v", grants, err)
	}
	want := []string{"Left behind in Proxmox VE: API token dev@pve!kubehenge-mcp-b. Delete it under Datacenter, Permissions, API Tokens"}
	if !slices.Equal(j.LeftBehind, want) || !strings.Contains(strings.Join(j.Log, "\n"), want[0]) {
		t.Errorf("left behind = %q", j.LeftBehind)
	}
}
