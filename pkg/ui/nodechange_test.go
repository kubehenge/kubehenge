package ui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestMemberViewsPreferTheVMOnALiveNodeAndMarkARemovedOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	h.accounts.mu.Lock()
	h.accounts.clusterNodes = []string{"pve2"}
	h.accounts.members = []pve.Member{{VMID: 100, Node: "pve1", Type: "qemu", Name: "kubehenge-cp-0"}}
	h.accounts.mu.Unlock()
	view := func() managementMember {
		var v struct {
			Members []managementMember `json:"managementMembers"`
		}
		decodeDemo(t, b.do("GET", "/api/setup", ""), &v)
		if len(v.Members) != 1 {
			t.Fatalf("members %+v", v.Members)
		}
		return v.Members[0]
	}
	if m := view(); m.Node != "pve1" || m.Removed == nil || !*m.Removed {
		t.Errorf("a VM on a removed node: %+v", m)
	}
	h.accounts.mu.Lock()
	h.accounts.members = []pve.Member{{VMID: 103, Node: "pve2", Type: "qemu", Name: "kubehenge-cp-0"}, {VMID: 100, Node: "pve1", Type: "qemu", Name: "kubehenge-cp-0"}}
	h.accounts.mu.Unlock()
	if m := view(); m.Node != "pve2" || m.Removed == nil || *m.Removed {
		t.Errorf("a replaced member: %+v", m)
	}
}

func TestOfflineHostRefusesAMemberNodeThatIsDownAndOnlyThen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.accounts.nodes = []pve.Node{{Node: "pve1"}, {Node: "pve2", Online: true}}
	u := user{ticket: &pve.Ticket{Username: "admin@pve"}}
	sight := memberSight{vms: []pve.Member{{VMID: 100, Node: "pve1", Name: "kubehenge-cp-0"}}, members: []string{"pve1", "pve2"}}
	next := &appliance.Settings{Nodes: []string{"pve2"}, NodeAddresses: []string{"10.0.0.11/24"}}
	err := h.server.offlineHost(t.Context(), u, sight, next)
	if _, refused := errorsAsSettings(err); !refused || !strings.Contains(err.Error(), "node pve1 is offline") {
		t.Errorf("a member node that is down: %v", err)
	}
	sight.members = []string{"pve2"}
	if err = h.server.offlineHost(t.Context(), u, sight, next); err != nil {
		t.Errorf("a node removed from the cluster: %v", err)
	}
}

func errorsAsSettings(err error) (settingsError, bool) {
	s, ok := err.(settingsError) //nolint:errorlint // the type is the answer, a wrapped one is another
	return s, ok
}

func TestRecreateWithNodesIsAcceptedAndRefusedOnAnOfflineHost(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock = time.Now()
	a, _, _ := managementWithTarget(t, h)
	admin := h.browser()
	admin.signIn("admin@pve")
	setUpBackups(t, admin)
	taken, err := a.TakeEtcdSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	node := a.SavedSettings().Nodes[0]
	h.accounts.mu.Lock()
	h.accounts.clusterNodes = []string{node, "pve2"}
	h.accounts.members = []pve.Member{{VMID: 100, Node: node, Type: "qemu", Name: "kubehenge-cp-0"}}
	h.accounts.nodes = []pve.Node{{Node: node}, {Node: "pve2", Online: true}}
	h.accounts.mu.Unlock()
	path := "/api/appliance/etcd-backups/snapshots/" + taken.Name + "/recreate"
	rec := admin.do("POST", path, `{"passphrase":"`+statePassphrase+`","nodes":["pve2"]}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "node "+node+" is offline") {
		t.Errorf("recreate on an offline host: %d %s", rec.Code, rec.Body)
	}
	h.accounts.mu.Lock()
	h.accounts.clusterNodes = []string{"pve2"}
	h.accounts.mu.Unlock()
	expect(t, admin.do("POST", path, `{"passphrase":"`+statePassphrase+`","nodes":["pve2"]}`), http.StatusAccepted)
	jobEnded(t, a)
}
