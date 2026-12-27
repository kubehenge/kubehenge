package pve

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

var bob = &Ticket{Username: "bob@pve", Ticket: "PVE:bob@pve:1", CSRF: "csrf-bob"}

func replyData(t *testing.T, w http.ResponseWriter, data any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		t.Error(err)
	}
}

// refuseInStatusLine answers as Proxmox VE does, with its message in the status line, which
// net/http cannot write.
func refuseInStatusLine(t *testing.T, w http.ResponseWriter, line string) {
	t.Helper()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "HTTP/1.1 "+line+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

// signedIn is the ticket a request carries, nil when none.
func signedIn(r *http.Request) *Ticket {
	c, err := r.Cookie("PVEAuthCookie")
	if err != nil {
		return nil
	}
	for _, t := range []*Ticket{alice, bob} {
		if c.Value == t.Ticket {
			return t
		}
	}
	return nil
}

func serveAPI(t *testing.T, mux *http.ServeMux) *Accounts {
	t.Helper()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccounts(Config{URL: srv.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// clusterResources is /cluster/resources as Proxmox VE filters it per user: alice holds
// Datastore.Audit and Sys.Audit everywhere, bob only on node one.
func clusterResources(t *testing.T) *Accounts {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/cluster/resources", func(w http.ResponseWriter, r *http.Request) {
		user := signedIn(r)
		if user == nil {
			http.Error(w, "no ticket", http.StatusUnauthorized)
			return
		}
		var all []map[string]any
		switch r.URL.Query().Get("type") {
		case "storage":
			all = []map[string]any{
				{"id": "storage/one/local-lvm", "storage": "local-lvm", "node": "one", "shared": 0, "content": "rootdir,images", "plugintype": "zfspool", "disk": 300, "maxdisk": 1000, "status": "available"},
				{"id": "storage/two/ceph", "storage": "ceph", "node": "two", "shared": 1, "content": "images", "plugintype": "rbd", "disk": 10, "maxdisk": 50, "status": "unknown"},
			}
		case "node":
			all = []map[string]any{
				{"id": "node/one", "node": "one", "status": "online", "mem": 4096, "maxmem": 16384},
				{"id": "node/two", "node": "two", "status": "offline"},
			}
		default:
			t.Errorf("resources of type %q", r.URL.Query().Get("type"))
		}
		visible := []map[string]any{}
		for _, res := range all {
			if user == alice || res["node"] == "one" {
				visible = append(visible, res)
			}
		}
		replyData(t, w, visible)
	})
	mux.HandleFunc("GET /api2/json/storage", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{
			{"storage": "local-lvm", "type": "zfspool", "sparse": 1},
			{"storage": "ceph", "type": "rbd"},
		})
	})
	return serveAPI(t, mux)
}

func TestAllocatesOnWriteFollowsTheStorageType(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for _, c := range []struct {
		s           Storage
		thin, known bool
	}{
		{Storage{Type: "lvm"}, false, true},
		{Storage{Type: "lvmthin"}, true, true},
		{Storage{Type: "rbd"}, true, true},
		{Storage{Type: "zfspool", Sparse: &yes}, true, true},
		{Storage{Type: "zfspool", Sparse: &no}, false, true},
		{Storage{Type: "zfspool"}, false, false},
		{Storage{Type: "zfs", Sparse: &no}, false, true},
		{Storage{Type: "dir"}, true, true},
		{Storage{Type: "nfs"}, true, true},
		{Storage{Type: "cifs", Preallocation: "off"}, true, true},
		{Storage{Type: "dir", Preallocation: "metadata"}, true, true},
		{Storage{Type: "dir", Preallocation: "falloc"}, false, true},
		{Storage{Type: "nfs", Preallocation: "full"}, false, true},
		{Storage{}, false, false},
	} {
		if thin, known := c.s.AllocatesOnWrite(); thin != c.thin || known != c.known {
			t.Errorf("%s %s: thin, known = %v, %v, want %v, %v", c.s.Type, c.s.Preallocation, thin, known, c.thin, c.known)
		}
	}
}

func TestStoragesShowSpaceOnlyWhereAvailable(t *testing.T) {
	t.Parallel()
	a := clusterResources(t)
	storages, err := a.Storages(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	want := []Storage{
		{Storage: "local-lvm", Node: "one", Type: "zfspool", Sparse: &yes, Content: []string{"rootdir", "images"}, Active: true, Avail: 700, Total: 1000},
		{Storage: "ceph", Node: "two", Type: "rbd", Shared: true, Content: []string{"images"}},
	}
	if !reflect.DeepEqual(storages, want) {
		t.Errorf("storages %+v, want %+v", storages, want)
	}
}

func TestAnswerCutAtTheLimitIsAnExplicitError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/cluster/resources", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, strings.Repeat("x", maxResponseBytes))
	})
	a := serveAPI(t, mux)
	_, err := a.Nodes(context.Background(), alice)
	if err == nil || !strings.Contains(err.Error(), "/api2/json/cluster/resources: the answer is larger than 1 MiB") {
		t.Fatalf("error = %v, want one naming the path and the 1 MiB limit", err)
	}
}

func TestListingsAreThoseTheUsersTicketMaySee(t *testing.T) {
	t.Parallel()
	a := clusterResources(t)
	ctx := context.Background()
	storages, err := a.Storages(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	if len(storages) != 1 || storages[0].Node != "one" {
		t.Errorf("bob's storages %+v", storages)
	}
	nodes, err := a.Nodes(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Node{{Node: "one", Online: true, Memory: 4096, MaxMemory: 16384}}; !reflect.DeepEqual(nodes, want) {
		t.Errorf("bob's nodes %+v, want %+v", nodes, want)
	}
	if _, err := a.Nodes(ctx, &Ticket{Ticket: "PVE:expired"}); !errors.Is(err, ErrAuthentication) {
		t.Errorf("an expired ticket: %v", err)
	}
}

func TestNodesTellOnlineFromOffline(t *testing.T) {
	t.Parallel()
	nodes, err := clusterResources(t).Nodes(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	// A node that is down reports no memory.
	want := []Node{{Node: "one", Online: true, Memory: 4096, MaxMemory: 16384}, {Node: "two"}}
	if !reflect.DeepEqual(nodes, want) {
		t.Errorf("nodes %+v, want %+v", nodes, want)
	}
}

func TestBridgeMTUsFollowThePortsOfABridgeThatListsNone(t *testing.T) {
	t.Parallel()
	ifaces := []NetworkIface{
		{Iface: "eno1", Type: "eth", MTU: 9000},
		{Iface: "eno2", Type: "eth"},
		{Iface: "bond0", Type: "bond", MTU: 9000},
		{Iface: "bond0.20", Type: "vlan", MTU: 1500},
		{Iface: "own", Type: "bridge", MTU: 1450, BridgePorts: "bond0"},
		{Iface: "onbond", Type: "bridge", BridgePorts: "bond0"},
		{Iface: "mixed", Type: "bridge", BridgePorts: "bond0 bond0.20"},
		{Iface: "portnone", Type: "bridge", BridgePorts: "bond0 eno2"},
		{Iface: "noports", Type: "bridge"},
		{Iface: "none", Type: "bridge", BridgePorts: "none"},
		{Iface: "ovs", Type: "OVSBridge", BridgePorts: "bond0"},
	}
	want := map[string]int{"own": 1450, "onbond": 9000, "mixed": 1500, "portnone": 1500, "noports": 1500, "none": 1500, "ovs": 1500}
	if got := BridgeMTUs(ifaces); !reflect.DeepEqual(got, want) {
		t.Errorf("MTUs %v, want %v", got, want)
	}
}

func TestNodesMakeNoVersionRequestAndNodeVersionsReadsTheOnlineOnes(t *testing.T) {
	t.Parallel()
	var versionReads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/cluster/resources", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{
			{"node": "one", "status": "online"}, {"node": "two", "status": "offline"},
		})
	})
	mux.HandleFunc("GET /api2/json/nodes/{node}/status", func(w http.ResponseWriter, _ *http.Request) { replyData(t, w, map[string]any{}) })
	mux.HandleFunc("GET /api2/json/nodes/{node}/version", func(w http.ResponseWriter, r *http.Request) {
		versionReads.Add(1)
		if r.PathValue("node") != "one" {
			t.Errorf("version asked for on %s", r.PathValue("node"))
		}
		replyData(t, w, map[string]any{"version": "8.4.1"})
	})
	a := serveAPI(t, mux)
	nodes, err := a.Nodes(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if n := versionReads.Load(); n != 0 {
		t.Errorf("Nodes made %d version requests, want none", n)
	}
	want := map[string]string{"one": "8.4.1"}
	if got := a.NodeVersions(context.Background(), alice, nodes); !reflect.DeepEqual(got, want) {
		t.Errorf("versions %v, want %v", got, want)
	}
}

func TestBridgesOfANodeNeedSysAuditOnIt(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/nodes/{node}/network", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("node") != "one" || signedIn(r) != alice {
			http.Error(w, "Permission check failed (/nodes/"+r.PathValue("node")+", Sys.Audit)", http.StatusForbidden)
			return
		}
		replyData(t, w, []map[string]any{
			{"iface": "vmbr0", "type": "bridge", "bridge_vlan_aware": 1, "comments": "  uplink\n", "bridge_ports": "bond0"},
			{"iface": "bond0", "type": "bond", "mtu": 9000},
			{"iface": "vmbr1", "type": "OVSBridge"},
		})
	})
	a := serveAPI(t, mux)
	ctx := context.Background()
	bridges, err := a.Bridges(ctx, alice, "one")
	if err != nil {
		t.Fatal(err)
	}
	want := []Bridge{{Bridge: "vmbr0", Node: "one", VLANAware: true, Comment: "uplink", MTU: 9000}, {Bridge: "vmbr1", Node: "one", MTU: 1500}}
	if !reflect.DeepEqual(bridges, want) {
		t.Errorf("bridges %+v, want %+v", bridges, want)
	}
	if _, err := a.Bridges(ctx, bob, "one"); !errors.Is(err, ErrForbidden) {
		t.Errorf("bob on node one: %v", err)
	}
	if _, err := a.Bridges(ctx, alice, "two/../one"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a node name with a path in it reached another node: %v", err)
	}
}

func TestAllowedNodesOfAnHARule(t *testing.T) {
	t.Parallel()
	nodes := []string{"one", "two", "three"}
	for _, c := range []struct {
		name string
		rule HARule
		want []string
	}{
		{"positive", HARule{Nodes: []string{"two", "one"}}, []string{"one", "two"}},
		{"negative", HARule{Nodes: []string{"three"}, Negative: true}, []string{"one", "two"}},
		{"positive on nodes that are gone", HARule{Nodes: []string{"four"}}, nil},
		{"negative on every node", HARule{Nodes: nodes, Negative: true}, nil},
		{"negative on none", HARule{Nodes: []string{}, Negative: true}, nodes},
	} {
		if got := c.rule.Allowed(nodes); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBridgesLeaveOutVNetsNotApplied(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/nodes/{node}/network", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{})
	})
	mux.HandleFunc("GET /api2/json/cluster/sdn/vnets", func(w http.ResponseWriter, r *http.Request) {
		all := []map[string]any{{"vnet": "live", "zone": "z"}, {"vnet": "draft", "zone": "z"}}
		if r.URL.Query().Get("running") == "1" {
			all = all[:1]
		}
		replyData(t, w, all)
	})
	mux.HandleFunc("GET /api2/json/cluster/sdn/zones", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{{"zone": "z", "type": "simple"}})
	})
	a := serveAPI(t, mux)
	bridges, err := a.Bridges(context.Background(), alice, "one")
	if err != nil {
		t.Fatal(err)
	}
	if len(bridges) != 1 || bridges[0].Bridge != "live" {
		t.Errorf("bridges %+v, want live alone", bridges)
	}
}

func TestBridgesListVNetsWithTheirZones(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/nodes/{node}/network", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{{"iface": "vmbr0", "type": "bridge"}})
	})
	mux.HandleFunc("GET /api2/json/cluster/sdn/vnets", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{
			{"vnet": "web", "zone": "evpn1", "type": "vnet", "alias": " Web tier ", "tag": 100},
			{"vnet": "corp", "zone": "vlanz", "type": "vnet", "vlanaware": 1},
			{"vnet": "dmz", "zone": "simplez", "type": "vnet"},
			{"vnet": "edge", "zone": "pinned", "type": "vnet"},
			{"vnet": "orphan", "type": "vnet"},
		})
	})
	mux.HandleFunc("GET /api2/json/cluster/sdn/zones", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{
			{"zone": "evpn1", "type": "evpn", "mtu": 1450},
			{"zone": "vlanz", "type": "vlan"},
			{"zone": "simplez", "type": "simple"},
			{"zone": "pinned", "type": "vxlan", "nodes": "two,three"},
		})
	})
	a := serveAPI(t, mux)
	bridges, err := a.Bridges(context.Background(), alice, "one")
	if err != nil {
		t.Fatal(err)
	}
	want := []Bridge{
		{Bridge: "vmbr0", Node: "one", MTU: defaultBridgeMTU},
		{Bridge: "corp", Node: "one", Zone: "vlanz", ZoneType: "vlan", VLANAware: true},
		{Bridge: "dmz", Node: "one", Zone: "simplez", ZoneType: "simple"},
		{Bridge: "web", Node: "one", Zone: "evpn1", ZoneType: "evpn", Alias: "Web tier", MTU: 1450},
	}
	if !reflect.DeepEqual(bridges, want) {
		t.Errorf("bridges %+v, want %+v", bridges, want)
	}
	for _, b := range bridges {
		if ref := b.Ref(); (b.Zone == "") != (ref == b.Bridge) || b.Zone != "" && ref != b.Zone+"/"+b.Bridge {
			t.Errorf("%s has reference %s", b.Bridge, ref)
		}
	}
}

func TestBridgesWithoutSDNAreTheNodesOwn(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"absent": http.StatusNotImplemented, "refused": http.StatusForbidden} {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api2/json/nodes/{node}/network", func(w http.ResponseWriter, _ *http.Request) {
			replyData(t, w, []map[string]any{{"iface": "vmbr0", "type": "bridge"}})
		})
		mux.HandleFunc("GET /api2/json/cluster/sdn/vnets", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "no SDN", status)
		})
		bridges, err := serveAPI(t, mux).Bridges(context.Background(), alice, "one")
		if want := []Bridge{{Bridge: "vmbr0", Node: "one", MTU: defaultBridgeMTU}}; err != nil || !reflect.DeepEqual(bridges, want) {
			t.Errorf("%s: bridges %+v, %v, want %+v", name, bridges, err, want)
		}
	}
}

func TestSplitBridge(t *testing.T) {
	t.Parallel()
	for ref, want := range map[string][2]string{"vmbr0": {LocalZone, "vmbr0"}, "evpn1/web": {"evpn1", "web"}} {
		if zone, name := SplitBridge(ref); zone != want[0] || name != want[1] {
			t.Errorf("%s: %s, %s, want %v", ref, zone, name, want)
		}
	}
}

func TestVLANZoneVNetsTagTheirTraffic(t *testing.T) {
	t.Parallel()
	for n, want := range map[Network]bool{
		{Zone: LocalZone}:                              false,
		{Zone: "z", ZoneType: "vlan"}:                  true,
		{Zone: "z", ZoneType: "evpn"}:                  false,
		{Zone: "z", ZoneType: "simple"}:                false,
		{Zone: "z"}:                                    false,
		{Zone: "z", ZoneType: "vlan", VLANAware: true}: false,
		{Zone: "z", ZoneType: "qinq"}:                  true,
		{Zone: "z", ZoneType: "qinq", VLANAware: true}: false,
	} {
		if got := n.TagsTraffic(); got != want {
			t.Errorf("%+v tags traffic: %v", n, got)
		}
	}
}

func TestNetworkOfABridge(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/cluster/sdn/zones/{zone}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("zone") == "locked" {
			http.Error(w, "Permission check failed (/sdn/zones/locked, SDN.Audit)", http.StatusForbidden)
			return
		}
		replyData(t, w, map[string]any{"zone": r.PathValue("zone"), "type": "vlan"})
	})
	mux.HandleFunc("GET /api2/json/cluster/sdn/vnets/{vnet}", func(w http.ResponseWriter, r *http.Request) {
		switch vnet := r.PathValue("vnet"); vnet {
		case "tenants":
			replyData(t, w, map[string]any{"vnet": vnet, "zone": "evpn1", "type": "vnet"})
		case "aware":
			replyData(t, w, map[string]any{"vnet": vnet, "zone": "vlanz", "type": "vnet", "vlanaware": true})
		case "unreadable":
			replyData(t, w, map[string]any{"vnet": vnet, "zone": "locked", "type": "vnet"})
		case "zoneless":
			replyData(t, w, map[string]any{"vnet": vnet})
		case "hidden":
			http.Error(w, "Permission check failed (/sdn/zones, SDN.Audit)", http.StatusForbidden)
		case "broken":
			refuseInStatusLine(t, w, "500 cfs-lock 'file-sdn_cfg' error: got lock request timeout")
		case "vmbr1", "badparam":
			// Newer releases refuse the name as a parameter, for a VNet that does not exist and for
			// one the user may not see alike.
			field, reason := "vnet", "could not find vnet '"+vnet+"'"
			if vnet == "badparam" {
				field, reason = "pending", "type check ('boolean') failed"
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			if err := json.NewEncoder(w).Encode(map[string]any{"data": nil, "errors": map[string]string{field: reason}}); err != nil {
				t.Error(err)
			}
		default:
			refuseInStatusLine(t, w, "500 sdn vnet object ID '"+vnet+"' does not exist")
		}
	})
	a := serveAPI(t, mux)
	ctx := context.Background()
	for bridge, want := range map[string]Network{
		"tenants":    {Zone: "evpn1", ZoneType: "vlan"},
		"aware":      {Zone: "vlanz", ZoneType: "vlan", VLANAware: true},
		"unreadable": {Zone: "locked"},
		"vmbr0":      {Zone: LocalZone},
		"vmbr1":      {Zone: LocalZone},
	} {
		if got, err := a.Network(ctx, alice, bridge); err != nil || got != want {
			t.Errorf("%s: %+v, %v, want %+v", bridge, got, err, want)
		}
	}
	if _, err := a.Network(ctx, alice, "zoneless"); err == nil || !strings.Contains(err.Error(), "names no zone for VNet zoneless") {
		t.Errorf("a VNet without a zone: %v", err)
	}
	if _, err := a.Network(ctx, alice, "hidden"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a VNet the user may not see: %v", err)
	}
	// Only a VNet Proxmox VE does not know means a plain bridge. Any other failure is no zone at all.
	for _, bridge := range []string{"broken", "badparam"} {
		if n, err := a.Network(ctx, alice, bridge); err == nil {
			t.Errorf("%s: a failed lookup gave %+v", bridge, n)
		}
	}
}

const destroyTask = "UPID:one:0001E240:00A1B2C3:6720F000:qmdestroy:100:alice@pve:"

// taskAPI destroys VMs: 100 in a task that runs for a while and ends well, 101 in one that fails,
// 102 not at all for want of VM.Allocate, and 103 in one that never ends.
type taskAPI struct {
	mu      sync.Mutex
	deletes []string
	polls   int
	// failFirst is how many of the first delete requests Proxmox VE refuses, as with a broken storage.
	failFirst int
}

func (f *taskAPI) accounts(t *testing.T) *Accounts {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api2/json/nodes/one/qemu/{vmid}", func(w http.ResponseWriter, r *http.Request) {
		if signedIn(r) != alice || r.Header.Get("Csrfpreventiontoken") != alice.CSRF {
			http.Error(w, "no ticket or CSRF token", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.deletes = append(f.deletes, r.PathValue("vmid")+"?"+r.URL.RawQuery)
		f.mu.Unlock()
		if len(f.deletes) <= f.failFirst {
			http.Error(w, "storage 'broken' is not online", http.StatusInternalServerError)
			return
		}
		if r.PathValue("vmid") == "102" {
			http.Error(w, "Permission check failed (/vms/102, VM.Allocate)", http.StatusForbidden)
			return
		}
		replyData(t, w, strings.Replace(destroyTask, ":100:", ":"+r.PathValue("vmid")+":", 1))
	})
	mux.HandleFunc("GET /api2/json/nodes/one/tasks/{upid}/status", func(w http.ResponseWriter, r *http.Request) {
		if signedIn(r) != alice {
			http.Error(w, "no ticket", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.polls++
		polls := f.polls
		f.mu.Unlock()
		upid := r.PathValue("upid")
		switch {
		case strings.Contains(upid, ":100:") && polls >= 2:
			replyData(t, w, map[string]any{"upid": upid, "status": "stopped", "exitstatus": "OK"})
		case strings.Contains(upid, ":101:"):
			replyData(t, w, map[string]any{"upid": upid, "status": "stopped", "exitstatus": "lvremove 'pve/vm-101-disk-0' error: Logical volume in use"})
		default:
			replyData(t, w, map[string]any{"upid": upid, "status": "running"})
		}
	})
	return serveAPI(t, mux)
}

func TestDeleteVMWaitsForItsTaskToEnd(t *testing.T) {
	t.Parallel()
	f := &taskAPI{}
	if err := f.accounts(t).DeleteVM(context.Background(), alice, "one", 100); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"100?purge=1&destroy-unreferenced-disks=1"}; !reflect.DeepEqual(f.deletes, want) {
		t.Errorf("deletes %v, want %v", f.deletes, want)
	}
	if f.polls != 2 {
		t.Errorf("%d task polls, want 2", f.polls)
	}
}

func TestDeleteVMRetriesOnceWithoutTheStorageSearch(t *testing.T) {
	t.Parallel()
	const search, plain = "100?purge=1&destroy-unreferenced-disks=1", "100?purge=1"
	for _, tc := range []struct {
		name    string
		fail    int
		queries []string
		failed  bool
	}{
		{"first try fails", 1, []string{search, plain}, false},
		{"both fail", 2, []string{search, plain}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &taskAPI{failFirst: tc.fail}
			err := f.accounts(t).DeleteVM(context.Background(), alice, "one", 100)
			f.mu.Lock()
			defer f.mu.Unlock()
			if (err != nil) != tc.failed || !slices.Equal(f.deletes, tc.queries) {
				t.Errorf("got %v with requests %v, want failure %v with %v", err, f.deletes, tc.failed, tc.queries)
			}
			if tc.failed && !strings.Contains(err.Error(), "may leave some of VM 100") {
				t.Errorf("the error does not say disks may be left: %v", err)
			}
		})
	}
}

func TestDeleteVMFailsWithTheTasksExitStatus(t *testing.T) {
	t.Parallel()
	err := (&taskAPI{}).accounts(t).DeleteVM(context.Background(), alice, "one", 101)
	if err == nil || !strings.Contains(err.Error(), "Logical volume in use") || !strings.Contains(err.Error(), ":qmdestroy:101:") {
		t.Errorf("got %v", err)
	}
}

func TestDeleteVMRefusedStartsNoWait(t *testing.T) {
	t.Parallel()
	f := &taskAPI{}
	if err := f.accounts(t).DeleteVM(context.Background(), alice, "one", 102); !errors.Is(err, ErrForbidden) {
		t.Errorf("got %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.polls != 0 {
		t.Errorf("%d task polls after a refused delete", f.polls)
	}
}

func TestDeleteVMStopsWaitingWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := (&taskAPI{}).accounts(t)
	// Cancelled once the first status has been read, so the wait before the next poll sees it.
	a.http.Transport = closeHook{next: a.http.Transport, matches: func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/status") }, after: cancel}
	err := a.DeleteVM(ctx, alice, "one", 103)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "waiting for proxmox VE task") {
		t.Errorf("got %v", err)
	}
}

func TestCardMACsReadsEveryCard(t *testing.T) {
	t.Parallel()
	got := cardMACs(map[string]string{"net0": "virtio=BC:24:11:2E:5D:6A,bridge=vmbr0,firewall=1", "net1": "e1000=bc:24:11:00:00:02,bridge=vmbr1", "name": "x=y"})
	slices.Sort(got)
	if want := []string{"bc:24:11:00:00:02", "bc:24:11:2e:5d:6a"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestStaleDigest(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"500 checksum mismatch (file change by other user?)":               true,
		"500 detected modified configuration - file changed by other user": true,
		"500 unable to open file":                                          false,
	} {
		if got := StaleDigest(fmt.Errorf("writing: %w", &APIError{Status: text})); got != want {
			t.Errorf("StaleDigest(%q) = %v, want %v", text, got, want)
		}
	}
}
