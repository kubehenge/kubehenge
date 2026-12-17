package appliance

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// healthy is an inventory the settings("pve1") pass against.
func healthy() *Inventory {
	return &Inventory{
		Storages: []pve.Storage{
			{Storage: "local-lvm", Node: "pve1", Type: "lvm", Content: []string{"images", "rootdir"}, Active: true, Avail: 200 * gib},
			{Storage: "local", Node: "pve1", Content: []string{"iso", "import", "vztmpl"}, Active: true, Avail: 50 * gib},
		},
		Nodes:         []pve.Node{{Node: "pve1", Online: true, Memory: 2 * gib, MaxMemory: 64 * gib}, {Node: "pve2", Online: true, Memory: 2 * gib, MaxMemory: 64 * gib}},
		Bridges:       map[string][]pve.Bridge{"pve1": {{Bridge: "vmbr0", Node: "pve1", CIDR: "10.0.0.5/24", Gateway: "10.0.0.1"}}},
		Pools:         map[string]bool{"other": true},
		Roles:         map[string]bool{"PVEAdmin": true},
		Users:         map[string]bool{"root@pam": true},
		Groups:        map[string]bool{},
		NodeAddresses: map[string][]netip.Addr{"pve1": {netip.MustParseAddr("10.0.0.5")}},
		Answering:     map[netip.Addr]bool{},
		ProxmoxURL:    "https://10.0.0.50:8006",
	}
}

// bucketed is settings with a bucket target, so the warning that the backups share a host stays out of
// the way of the checks that expect none.
func bucketed(node string) *Settings {
	s := settings(node)
	s.BackupTargets = []BackupTarget{{Name: "minio", Bucket: "kubehenge"}}
	return s
}

func mentions(t *testing.T, messages []string, parts ...string) {
	t.Helper()
	for _, m := range messages {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(m, p)
		}
		if ok {
			return
		}
	}
	t.Errorf("no message holds all of %q in %q", parts, messages)
}

func TestPreflightRefusesAnOnlineNodeBelowTheSupportedVersion(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.NodeVersions = map[string]string{"pve1": "9.0.3", "pve2": "8.4.1"}
	f := bucketed("pve1").Preflight(inv, false)
	mentions(t, f.Errors, "Node pve2 runs Proxmox VE 8.4.1", "Upgrade it to Proxmox VE 9 first")
	if len(f.Errors) != 1 {
		t.Errorf("errors = %q, want only the version of pve2", f.Errors)
	}
}

func TestPreflightSkipsAnOfflineNodeBelowTheSupportedVersion(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.NodeVersions, inv.Nodes[1].Online = map[string]string{"pve1": "9.0.3", "pve2": "8.4.1"}, false
	if f := bucketed("pve1").Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("errors = %q, want none", f.Errors)
	}
}

func TestPreflightPassesAHealthyCluster(t *testing.T) {
	t.Parallel()
	f := bucketed("pve1").Preflight(healthy(), false)
	if len(f.Errors) != 0 || len(f.Warnings) != 0 {
		t.Errorf("findings = %+v", f)
	}
	if len(f.PodRanges) != 1 || len(f.ServiceRanges) != 1 {
		t.Errorf("the chosen ranges are missing: %+v", f)
	}
}

func TestPreflightStoragesNeedTheContentActiveAndEnabledOnEveryNode(t *testing.T) {
	t.Parallel()
	two := settings("pve1")
	two.Nodes, two.NodeAddresses = []string{"pve1", "pve2"}, []string{"10.0.0.11/24", "10.0.0.12/24"}
	for _, c := range []struct {
		change func(*Inventory)
		parts  []string
	}{
		{func(i *Inventory) { i.Storages[1].Content = []string{"iso"} }, []string{"Storage local on node pve1", "import content type", "Datacenter, Storage, Edit, Content"}},
		{func(i *Inventory) { i.Storages[1].Content = []string{"import"} }, []string{"Storage local on node pve1", "iso content type"}},
		{func(i *Inventory) { i.Storages[0].Content = []string{"rootdir"} }, []string{"Storage local-lvm on node pve1", "images content type"}},
		{func(i *Inventory) { i.Storages[0].Active = false }, []string{"Storage local-lvm is not active on node pve1"}},
		{func(i *Inventory) { i.Storages = i.Storages[1:] }, []string{"Storage local-lvm is not enabled on node pve1", "Datacenter, Storage, Edit, Nodes"}},
		{func(i *Inventory) { i.Storages[0].Avail = 10 * gib }, []string{"Storage local-lvm has 10.0 GiB free on pve1 for 32.0 GiB of disks."}},
	} {
		inv := healthy()
		c.change(inv)
		mentions(t, settings("pve1").Preflight(inv, false).Errors, c.parts...)
	}
	// pve2 has neither storage.
	f := two.Preflight(healthy(), false)
	mentions(t, f.Errors, "Storage local-lvm is not enabled on node pve2")
	mentions(t, f.Errors, "Storage local is not enabled on node pve2")
}

func TestPreflightNamesAStorageOnceThatTwoChoicesShare(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.Storages[1].Active = false
	n := 0
	for _, e := range settings("pve1").Preflight(inv, false).Errors {
		if strings.Contains(e, "Storage local is not active on node pve1") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the inactive storage is named %d times, want once", n)
	}
}

func TestPreflightWorkloadStoragesMustExistAndTakeImages(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.WorkloadDatastores = []string{"local-lvm", "gone", "local"}
	f := s.Preflight(healthy(), false)
	mentions(t, f.Errors, "Workload storage gone does not exist")
	mentions(t, f.Errors, "Workload storage local lacks the images content type")
	if len(f.Errors) != 2 {
		t.Errorf("only the two bad storages are findings: %+v", f.Errors)
	}
}

func TestPreflightSavedWorkloadStorageTheUserCannotSeeIsAWarning(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.WorkloadDatastores = []string{"local-lvm", "gone", "local"}
	inv := healthy()
	inv.SavedWorkload = []string{"gone", "local"}
	f := s.Preflight(inv, false)
	mentions(t, f.Warnings, "Workload storage gone does not exist")
	mentions(t, f.Warnings, "Workload storage local lacks the images")
	if len(f.Errors) != 0 {
		t.Errorf("a saved storage is no error: %+v", f.Errors)
	}
	inv.SavedWorkload = []string{"gone"}
	mentions(t, s.Preflight(inv, false).Errors, "Workload storage local lacks the images")
}

func TestPreflightSharedStorageHoldsEveryNodesDisks(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.Nodes, s.NodeAddresses = []string{"pve1", "pve2", "pve3"}, []string{"10.0.0.11/24", "10.0.0.12/24", "10.0.0.13/24"}
	inv := healthy()
	inv.Nodes = append(inv.Nodes, pve.Node{Node: "pve3", Online: true, MaxMemory: 64 * gib})
	inv.Storages = nil
	for _, n := range s.Nodes {
		inv.Storages = append(inv.Storages,
			pve.Storage{Storage: "local-lvm", Node: n, Type: "lvm", Shared: true, Content: []string{"images"}, Active: true, Avail: 80 * gib},
			pve.Storage{Storage: "local", Node: n, Content: []string{"iso", "import"}, Active: true, Avail: 50 * gib})
	}
	inv.Bridges = map[string][]pve.Bridge{}
	f := s.Preflight(inv, false)
	mentions(t, f.Errors, "Storage local-lvm has 80.0 GiB free, shared by every node, for 96.0 GiB of disks.")
	if len(f.Errors) != 1 {
		t.Errorf("one shared storage is one finding: %+v", f.Errors)
	}
	for i := range inv.Storages {
		if inv.Storages[i].Storage == "local-lvm" {
			inv.Storages[i].Avail = 100 * gib
		}
	}
	if f = s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Fatalf("96 GiB of disks on 100 GiB shared: %+v", f)
	}
}

func TestPreflightCountsAreSingularForOne(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.NodeAddresses = []string{"10.0.0.11/24"}
	inv := healthy()
	inv.Nodes[0].Memory = 63 * gib
	f := s.Preflight(inv, false)
	mentions(t, f.Errors, "its 1 management VM need")
}

func TestPreflightDiskSpaceByHowTheStorageAllocates(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for _, c := range []struct {
		name    string
		storage pve.Storage
		thin    bool
		unknown bool
	}{
		{"thick LVM", pve.Storage{Type: "lvm"}, false, false},
		{"LVM-thin", pve.Storage{Type: "lvmthin"}, true, false},
		{"sparse ZFS", pve.Storage{Type: "zfspool", Sparse: &yes}, true, false},
		{"thick ZFS", pve.Storage{Type: "zfspool", Sparse: &no}, false, false},
		{"ZFS of unknown sparseness", pve.Storage{Type: "zfspool"}, false, true},
		{"Ceph RBD", pve.Storage{Type: "rbd"}, true, false},
		{"raw files on a directory", pve.Storage{Type: "dir"}, true, false},
		{"raw files on NFS", pve.Storage{Type: "nfs"}, true, false},
		{"raw files on CIFS", pve.Storage{Type: "cifs"}, true, false},
		{"files preallocated with falloc", pve.Storage{Type: "dir", Preallocation: "falloc"}, false, false},
		{"unknown type", pve.Storage{}, false, true},
	} {
		inv := healthy()
		inv.Storages[0].Type, inv.Storages[0].Sparse, inv.Storages[0].Preallocation = c.storage.Type, c.storage.Sparse, c.storage.Preallocation
		inv.Storages[0].Avail = 10 * gib
		f := settings("pve1").Preflight(inv, false)
		switch {
		case c.unknown:
			mentions(t, f.Warnings, "Storage local-lvm has 10.0 GiB free on pve1 for 32.0 GiB of disks.", "did not say")
		case c.thin:
			mentions(t, f.Warnings, "Storage local-lvm ("+c.storage.Type+") has 10.0 GiB free on pve1 for 32.0 GiB of disks. Writes fail once it fills.")
		default:
			mentions(t, f.Errors, "Storage local-lvm has 10.0 GiB free on pve1 for 32.0 GiB of disks. Free space there")
		}
		if (c.thin || c.unknown) && len(f.Errors) != 0 {
			t.Errorf("%s: errors %q", c.name, f.Errors)
		}
	}
}

func TestPreflightBridgeMustExistOnEveryNode(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.Bridges["pve1"] = []pve.Bridge{{Bridge: "vmbr1", Node: "pve1"}}
	mentions(t, settings("pve1").Preflight(inv, false).Errors, "Node pve1 has no bridge vmbr0", "pve1, System, Network")
	delete(inv.Bridges, "pve1")
	if f := settings("pve1").Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("bridges that could not be read must not fail the run: %+v", f)
	}
}

func TestPreflightRefusesASimpleVNetOnSeveralNodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		zoneType string
		nodes    []string
		refused  bool
	}{
		{"simple", []string{"pve1", "pve2"}, true},
		{"simple", []string{"pve1"}, false},
		{"vxlan", []string{"pve1", "pve2"}, false},
	} {
		s := settings(tc.nodes[0])
		s.Nodes = tc.nodes
		s.Bridge = "z/tenants"
		inv := healthy()
		inv.Networks = map[string]pve.Network{"tenants": {Zone: "z", ZoneType: tc.zoneType}}
		inv.Bridges = map[string][]pve.Bridge{}
		for _, n := range tc.nodes {
			inv.Bridges[n] = []pve.Bridge{{Bridge: "tenants", Node: n, Zone: "z"}}
		}
		f := s.Preflight(inv, false)
		if tc.refused {
			mentions(t, f.Errors, "VNet tenants is in a simple zone, which does not connect nodes")
		} else if slices.ContainsFunc(f.Errors, func(e string) bool { return strings.Contains(e, "simple zone") }) {
			t.Errorf("%s on %v: %+v", tc.zoneType, tc.nodes, f.Errors)
		}
	}
}

func TestPreflightRefusesAnMTUAboveTheBridges(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.MTU = 9000
	inv := healthy()
	inv.Bridges["pve1"][0].MTU = 1500
	mentions(t, s.Preflight(inv, false).Errors, "Bridge vmbr0 has MTU 1500 on node pve1", "Use 1500 or less")
	s.MTU = 1500
	if f := s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("an MTU equal to the bridge's: %+v", f.Errors)
	}
	// A VNet is judged by its zone's MTU.
	s.Bridge, s.MTU = "evpn/tenants", 1500
	inv.Networks = map[string]pve.Network{"tenants": {Zone: "evpn", ZoneType: "evpn"}}
	inv.Bridges["pve1"] = []pve.Bridge{{Bridge: "tenants", Node: "pve1", Zone: "evpn", MTU: 1450}}
	mentions(t, s.Preflight(inv, false).Errors, "Bridge evpn/tenants has MTU 1450 on node pve1")
}

func TestPreflightLeavesTheMTUAloneWhereTheBridgesIsUnknown(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.MTU = 9000
	// Proxmox VE did not list the bridge's MTU (0), nor the bridges at all, nor a VNet's zone MTU.
	inv := healthy()
	if f := s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("a bridge without a known MTU: %+v", f.Errors)
	}
	delete(inv.Bridges, "pve1")
	if f := s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("bridges that could not be read: %+v", f.Errors)
	}
	s.Bridge, s.WorkloadBridges = "evpn/tenants", []string{"evpn/tenants"}
	inv = healthy()
	inv.Bridges["pve1"] = []pve.Bridge{{Bridge: "tenants", Node: "pve1", Zone: "evpn"}}
	if f := s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("a VNet in a zone without an MTU: %+v", f.Errors)
	}
}

func TestPreflightVNetMustReachEveryNodeWhereItCanBeRead(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.Bridge = "evpn/tenants"
	inv := healthy()
	inv.Networks = map[string]pve.Network{"tenants": {Zone: "evpn", ZoneType: "evpn"}}
	mentions(t, s.Preflight(inv, false).Errors, "Node pve1 does not carry VNet tenants. Add the node to zone evpn")
	inv.Bridges["pve1"] = append(inv.Bridges["pve1"], pve.Bridge{Bridge: "tenants", Node: "pve1", Zone: "evpn"})
	if f := s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("a VNet the node carries: %+v", f.Errors)
	}
	// A VNet the user may not read is listed on no node, and Proxmox VE judges it at the clone.
	inv = healthy()
	if f := s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("a VNet that could not be read must not fail the run: %+v", f.Errors)
	}
}

func TestPreflightTemplateBuildPlace(t *testing.T) {
	t.Parallel()
	build := func(r TemplateRefresh) *Settings {
		s := settings("pve1")
		r.Enabled = true
		s.TemplateRefresh = &r
		return s
	}
	// pve2 is online but carries no storage and no bridge.
	inv := healthy()
	inv.Bridges["pve2"] = []pve.Bridge{{Bridge: "vmbr1", Node: "pve2"}}
	f := build(TemplateRefresh{Node: "pve2"}).Preflight(inv, false)
	mentions(t, f.Errors, "Storage local-lvm is not enabled on node pve2", "template build storage")
	mentions(t, f.Warnings, "Node pve2 has no bridge vmbr0", "template build bridge", "Talos")

	inv.Storages = append(inv.Storages, pve.Storage{Storage: "fast", Node: "pve2", Content: []string{"images"}, Active: true, Avail: 200 * gib})
	f = build(TemplateRefresh{Node: "pve2", Storage: "fast", Bridge: "vmbr9"}).Preflight(inv, false)
	mentions(t, f.Warnings, "Node pve2 has no bridge vmbr9")
	if len(f.Errors) != 0 {
		t.Errorf("storage fast is on pve2, and a missing bridge only warns: %v", f.Errors)
	}

	inv = healthy()
	inv.Storages[0].Content = []string{"rootdir"}
	inv.Bridges["pve1"] = []pve.Bridge{{Bridge: "vmbr1", Node: "pve1"}}
	s := build(TemplateRefresh{Storage: "local-lvm", Bridge: "vmbr1"})
	f = s.Preflight(inv, false)
	mentions(t, f.Errors, "Storage local-lvm on node pve1 lacks the images content type")

	inv = healthy()
	inv.Nodes[1].Online = false
	mentions(t, build(TemplateRefresh{Node: "pve2"}).Preflight(inv, false).Errors, "Node pve2 is offline", "template build node")
	mentions(t, build(TemplateRefresh{Node: "pve9"}).Preflight(healthy(), false).Errors, "Node pve9 is not in the Proxmox VE cluster", "template build node")
}

func TestPreflightWarnsOfABuildVLANOnATaggingVNet(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.Networks = map[string]pve.Network{"corp": {Zone: "qz", ZoneType: "qinq"}}
	s := settings("pve1")
	s.TemplateRefresh = &TemplateRefresh{Enabled: true, Bridge: "qz/corp", VLAN: 20}
	mentions(t, s.Preflight(inv, false).Warnings, "Template build: VNet corp is in a VLAN zone and tags already")
	s.TemplateRefresh.VLAN = 0
	for _, e := range s.Preflight(inv, false).Warnings {
		if strings.Contains(e, "tags already") {
			t.Errorf("an untagged build: %s", e)
		}
	}
}

func TestPreflightTemplateBuildDefaultsAndOff(t *testing.T) {
	t.Parallel()
	// Unset, the build takes the first management node, workload storage and workload bridge.
	s := settings("pve1")
	s.WorkloadDatastores, s.WorkloadBridges = []string{"fast", "local-lvm"}, []string{"vmbr7", "vmbr0"}
	s.TemplateRefresh = &TemplateRefresh{Enabled: true}
	withFast := healthy()
	withFast.Storages = append(withFast.Storages, pve.Storage{Storage: "fast", Node: "pve2", Content: []string{"images"}, Active: true, Avail: 200 * gib})
	f := s.Preflight(withFast, false)
	mentions(t, f.Errors, "Storage fast is not enabled on node pve1")
	mentions(t, f.Warnings, "Node pve1 has no bridge vmbr7")

	s.TemplateRefresh = &TemplateRefresh{Enabled: false}
	if f = s.Preflight(withFast, false); len(f.Errors) != 0 {
		t.Errorf("refresh off must not check the build place: %v", f.Errors)
	}

	// An inventory without storages, bridges or nodes leaves the checks out.
	s.TemplateRefresh = &TemplateRefresh{Enabled: true, Node: "pve2"}
	inv := healthy()
	inv.Storages, inv.Bridges, inv.Nodes = nil, nil, nil
	if f = s.Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("unreadable inventory: %v", f.Errors)
	}
}

func TestPreflightNodeMemory(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.Nodes, s.NodeAddresses = []string{"pve1"}, []string{"10.0.0.11/24", "10.0.0.12/24", "10.0.0.13/24"}
	inv := healthy()
	inv.Nodes[0].MaxMemory, inv.Nodes[0].Memory = 16*gib, 6*gib
	f := s.Preflight(inv, false)
	mentions(t, f.Errors, "Node pve1 has 10.0 GiB memory free", "its 3 management VMs need 12.0 GiB")
	inv.Nodes[0].Memory = 2 * gib
	for _, e := range s.Preflight(inv, false).Errors {
		if strings.Contains(e, "memory") {
			t.Errorf("14 GiB free for 12 GiB: %s", e)
		}
	}
}

func TestPreflightOfflineOrUnknownNode(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.Nodes[0].Online = false
	mentions(t, settings("pve1").Preflight(inv, false).Errors, "Node pve1 is offline")
	mentions(t, settings("pve9").Preflight(healthy(), false).Errors, "Node pve9 is not in the Proxmox VE cluster")
}

func TestPreflightAddressesInUse(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.Answering[netip.MustParseAddr("10.0.0.11")] = true
	inv.Answering[netip.MustParseAddr("10.0.0.10")] = true
	f := settings("pve1").Preflight(inv, false)
	mentions(t, f.Errors, "Address 10.0.0.11 already answers")
	mentions(t, f.Errors, "Address 10.0.0.10 already answers")
	if f := settings("pve1").Preflight(inv, true); len(f.Errors) != 0 {
		t.Errorf("the module's own VMs answer once its state exists: %+v", f)
	}
}

func TestPreflightNamesTheModuleWouldCreate(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.Pools["kubehenge"] = true
	inv.Roles["kubehenge-audit"] = true
	inv.Users["kubehenge-provisioner@pve"] = true
	inv.Groups["kubehenge-clusters"] = true
	f := settings("pve1").Preflight(inv, false)
	mentions(t, f.Errors, "Pool kubehenge exists", "Datacenter, Permissions, Pools")
	mentions(t, f.Errors, "Role kubehenge-audit exists")
	mentions(t, f.Errors, "User kubehenge-provisioner@pve exists")
	mentions(t, f.Errors, "Group kubehenge-clusters exists")
	if f := settings("pve1").Preflight(inv, true); len(f.Errors) != 0 {
		t.Errorf("the state owns them: %+v", f)
	}
	// A role of a feature that is off is no collision.
	inv = healthy()
	inv.Roles["kubehenge-ha"] = true
	if f := settings("pve1").Preflight(inv, false); len(f.Errors) != 0 {
		t.Errorf("HA is off: %+v", f)
	}
	on := settings("pve1")
	on.ProxmoxHA = true
	mentions(t, on.Preflight(inv, false).Errors, "Role kubehenge-ha exists")
}

func TestPreflightWarnsOfVMsSharingNodes(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	s.NodeAddresses = []string{"10.0.0.11/24", "10.0.0.12/24", "10.0.0.13/24"}
	mentions(t, s.Preflight(healthy(), false).Warnings, "3 management VMs share 1 Proxmox VE node.", "Choose 3 nodes")
	s.Nodes = []string{"pve1", "pve2"}
	mentions(t, s.Preflight(healthy(), false).Warnings, "3 management VMs share 2 Proxmox VE nodes.")
	s.Nodes = []string{"pve1", "pve2", "pve3"}
	for _, w := range s.Preflight(healthy(), false).Warnings {
		if strings.Contains(w, "share") {
			t.Errorf("one VM per node: %s", w)
		}
	}
}

func TestPreflightWarnsWhenTheBackupVolumeSharesAHostWithoutABucket(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	inv := healthy()
	mentions(t, s.Preflight(inv, false).Warnings, SameHostWarning)
	s = bucketed("pve1")
	for _, w := range s.Preflight(inv, false).Warnings {
		if w == SameHostWarning {
			t.Errorf("a bucket target is set: %s", w)
		}
	}
	s.BackupTargets = nil
	for i := range inv.Storages {
		inv.Storages[i].Shared = true
	}
	for _, w := range s.Preflight(inv, false).Warnings {
		if w == SameHostWarning {
			t.Errorf("shared storage on two nodes: %s", w)
		}
	}
	inv.Nodes = inv.Nodes[:1]
	mentions(t, s.Preflight(inv, false).Warnings, SameHostWarning)
}

func TestPreflightWarnsWhenTheAPIAddressIsOneNodes(t *testing.T) {
	t.Parallel()
	port, servers := serveDNS(t, fakeDNS{records: map[string][]netip.Addr{"pve1.": {netip.MustParseAddr("10.0.0.5")}}})
	for _, url := range []string{"https://10.0.0.5:8006", "https://pve1:8006"} {
		inv := healthy()
		inv.ProxmoxURL, inv.DNSPort = url, port
		s := settings("pve1")
		s.DNSServers = servers
		mentions(t, s.Preflight(inv, false).Warnings, "is node pve1 alone")
	}
}

// Fails on a build without checkAPIFamily, which lets an IPv4-only management cluster be set up
// against an IPv6 API address and fail only once capmox cannot reach it.
func TestPreflightRefusesAnAPIAddressTheNodesHaveNoFamilyFor(t *testing.T) {
	t.Parallel()
	ipv6Only := settings("pve1")
	ipv6Only.IPFamilies, ipv6Only.NodeAddresses, ipv6Only.APIAddress, ipv6Only.Gateway = []string{"IPv6"}, nil, "fd00:1::10", ""
	ipv6Only.NodeAddressesIPv6, ipv6Only.GatewayIPv6, ipv6Only.DNSServers = []string{"fd00:1::11/64"}, "fd00:1::1", []string{"fd00:1::1"}
	dual := settings("pve1")
	dual.IPFamilies, dual.NodeAddressesIPv6, dual.GatewayIPv6 = []string{"IPv4", "IPv6"}, []string{"fd00:1::11/64"}, "fd00:1::1"
	for _, c := range []struct {
		name, url string
		s         *Settings
		refused   string
	}{
		{"IPv6 API, IPv4 nodes", "https://[fd99:21:99::2]:8006", settings("pve1"), "no IPv6 address, so they cannot reach the Proxmox VE API at fd99:21:99::2. Give them IPv6 addresses, or move the appliance to an IPv4 address"},
		{"IPv4 API, IPv6 nodes", "https://172.21.99.2:8006", ipv6Only, "no IPv4 address, so they cannot reach the Proxmox VE API at 172.21.99.2"},
		{"IPv6 API, dual-stack nodes", "https://[fd99:21:99::2]:8006", dual, ""},
		{"IPv4 API, IPv4 nodes", "https://172.21.99.2:8006", settings("pve1"), ""},
		{"a name, which either family may reach", "https://pve.example.org:8006", ipv6Only, ""},
	} {
		inv := healthy()
		inv.ProxmoxURL = c.url
		errs := c.s.Preflight(inv, false).Errors
		if c.refused != "" {
			mentions(t, errs, c.refused, "certificate lists")
			continue
		}
		for _, e := range errs {
			if strings.Contains(e, "cannot reach the Proxmox VE API") {
				t.Errorf("%s: refused: %s", c.name, e)
			}
		}
	}
}

func TestPreflightWarnsOfRangesOverlappingTheNetworks(t *testing.T) {
	t.Parallel()
	inv := healthy()
	inv.Bridges["pve1"] = append(inv.Bridges["pve1"], pve.Bridge{Bridge: "vmbr1", Node: "pve1", CIDR: "10.244.7.1/24", Gateway: "10.96.0.1"})
	inv.NodeAddresses["pve2"] = []netip.Addr{netip.MustParseAddr("172.20.3.4")}
	s := settings("pve1")
	s.PodSubnets, s.ServiceSubnets = []string{"10.244.0.0/16"}, []string{"10.96.0.0/12"}
	f := s.Preflight(inv, false)
	mentions(t, f.Warnings, "pod range 10.244.0.0/16 overlaps the network 10.244.7.0/24 on bridge vmbr1 of node pve1")
	mentions(t, f.Warnings, "service range 10.96.0.0/12 overlaps the gateway 10.96.0.1 of bridge vmbr1")
	if len(f.PodRanges) != 1 || f.PodRanges[0] != "10.244.0.0/16" {
		t.Errorf("ranges = %+v", f)
	}
	s.ServiceSubnets = []string{"172.20.0.0/16"}
	mentions(t, s.Preflight(inv, false).Warnings, "service range 172.20.0.0/16 overlaps the address 172.20.3.4 of node pve2")
}

func TestPreflightWarnsOfHardDisksUnderTheVMDatastore(t *testing.T) {
	t.Parallel()
	two := bucketed("pve1")
	two.Nodes, two.NodeAddresses = []string{"pve1", "pve2"}, []string{"10.0.0.11/24", "10.0.0.12/24"}
	for name, c := range map[string]struct {
		hdd  map[string]map[string]bool
		want []string
	}{
		"lvmthin on hdd":                           {map[string]map[string]bool{"pve1": {"local-lvm": true}}, []string{"Storage local-lvm sits on hard disks on pve1.", "SSD or NVMe", "time out", "SSD-backed storage"}},
		"two nodes on hdd":                         {map[string]map[string]bool{"pve1": {"local-lvm": true}, "pve2": {"local-lvm": true}}, []string{"on pve1, pve2."}},
		"zfs mirror of ssd, mixed, nfs or refused": {nil, nil},
		"another storage on hdd":                   {map[string]map[string]bool{"pve1": {"local": true}}, nil},
	} {
		inv := healthy()
		inv.HDDOnly = c.hdd
		warnings := two.Preflight(inv, false).Warnings
		if c.want == nil {
			for _, w := range warnings {
				if strings.Contains(w, "hard disks") {
					t.Errorf("%s: warned %q", name, w)
				}
			}
			continue
		}
		mentions(t, warnings, c.want...)
	}
}
