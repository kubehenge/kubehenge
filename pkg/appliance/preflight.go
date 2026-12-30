package appliance

import (
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// What each management VM takes of its node and storage. They are the module's defaults, which the
// setup does not change.
const (
	vmMemoryMiB = 4096
	vmDiskGiB   = 32
	gib         = int64(1) << 30
	mib         = int64(1) << 20
)

// The names the module gives what it creates in Proxmox VE. They are its defaults, which the setup
// does not change, and a run that finds one taken fails deep in the apply log.
const moduleName = "kubehenge"

var modulePools = []string{"kubehenge-management", "kubehenge", "kubehenge-templates"}

// Inventory is what a preflight reads of Proxmox VE with the user's session. A nil map or slice
// means it could not be read, and the checks that need it are left out rather than failing.
type Inventory struct {
	Storages []pve.Storage
	Nodes    []pve.Node
	// NodeVersions are the online nodes' pve-manager versions, by node. A node missing from it has
	// no version known.
	NodeVersions map[string]string
	// Bridges are by node.
	Bridges map[string][]pve.Bridge
	// Networks are where Proxmox VE has each bridge the settings name, by its name. A bridge whose
	// VNet the user may not read is missing.
	Networks map[string]pve.Network
	// Pools, Roles, Users and Groups are the IDs that exist.
	Pools, Roles, Users, Groups map[string]bool
	// HDDOnly are the storages, by node, whose physical disks are all hard disks. A storage whose
	// disks could not be read or are not all known is missing.
	HDDOnly map[string]map[string]bool
	// ManagementRuns is set when the management pool holds VMs or the backup VM exists: a
	// management cluster runs here already.
	ManagementRuns bool
	// NodeAddresses are the Proxmox VE nodes' own addresses, by node.
	NodeAddresses map[string][]netip.Addr
	// Answering are the addresses a host answers on by ping or TCP.
	Answering map[netip.Addr]bool
	// SavedWorkload are the workload datastores of the saved setup. One of them that the user cannot
	// see is a warning, as the user may be changing something else.
	SavedWorkload []string
	// ProxmoxURL is the Proxmox VE API address the management cluster's controllers will use.
	ProxmoxURL string
	// NextID is the datacenter's next-id option. Zero means it is unset, or the user may not read it.
	NextID pve.NextID
	// UsedVMIDs are the IDs of the VMs and containers the user sees. Nil means they could not be
	// read.
	UsedVMIDs map[int]bool
	// Placed is the live node of each management member of a running cluster, by index, empty where
	// a member has none. Nil means it is not known or there is no cluster.
	Placed []string
	// APIReach is what the Proxmox VE firewalls let in on the API port. Nil means it could not be
	// read.
	APIReach *pve.APIReach
	// Route is how traffic reaches the API endpoint from the appliance. The management cluster's
	// nodes reach it in the endpoint's families. Its Endpoints are what the appliance itself resolves
	// the URL's host to.
	Route APIRoute
	// DNSPort and DNSTimeout are the port the DNS servers listen on and how long each has to answer.
	// The zero values are 53 and three seconds.
	DNSPort    string
	DNSTimeout time.Duration
}

// Findings are what a preflight found. Errors stop the run, warnings do not. Each names the node,
// storage or object and the fix.
type Findings struct {
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
	// MissingRoots are the roots that hosts presented and the Site CA lacks. Adding them to the Site
	// CA makes the nodes trust those hosts' chains.
	MissingRoots []MissingRoot `json:"missingRoots,omitempty"`
	// PodRanges and ServiceRanges are the ranges the run will use, set or chosen.
	PodRanges     []string `json:"podRanges,omitempty"`
	ServiceRanges []string `json:"serviceRanges,omitempty"`
}

// moduleNames are the pools, roles, users and groups the module creates for the settings.
func (s *Settings) moduleNames() moduleObjects {
	roles := []string{
		"audit", "templates-audit", "allocate-space", "cluster-vms", "cluster-storage", "provisioner-pools", "provisioner-users", "provisioner-realm",
		"cluster-api-vms", "cluster-api-templates", "cluster-api-bootstrap", "cluster-api-network", "management-csi", "management-csi-protection",
	}
	users := []string{"cluster-api", "provisioner", "management-csi", "management-zones"}
	groups := []string{"clusters", "tokens"}
	if s.GivesClusterSysAudit() {
		groups = append(groups, "clusters-audit")
	}
	if s.ProxmoxHA {
		roles, users = append(roles, "ha"), append(users, "ha")
	}
	if s.RestoresEtcd() {
		roles, users = append(roles, "etcd-restore"), append(users, "etcd-restore")
	}
	if slices.ContainsFunc(s.WorkloadBridges, func(b string) bool { zone, _ := pve.SplitBridge(b); return zone != pve.LocalZone }) {
		roles = append(roles, "provisioner-network")
	}
	if s.RefreshesTemplates() {
		roles = append(roles, "template-builder-vms", "template-builder-files", "template-builder-network")
		users = append(users, "template-builder")
	}
	prefix := func(names []string, suffix string) []string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = moduleName + "-" + n + suffix
		}
		return out
	}
	return moduleObjects{pools: modulePools, roles: prefix(roles, ""), users: prefix(users, "@pve"), groups: prefix(groups, "")}
}

// moduleObjects are the IDs of what the module creates, by kind.
type moduleObjects struct{ pools, roles, users, groups []string }

// vmsOn counts the management VMs each node gets: the nodes are taken in turn.
func (s *Settings) vmsOn() map[string]int {
	counts := map[string]int{}
	for i := range s.NodeCount() {
		if len(s.Nodes) > 0 {
			counts[s.Nodes[i%len(s.Nodes)]]++
		}
	}
	return counts
}

// Preflight checks the settings against what Proxmox VE reports, before the module runs. owned tells
// that the module's state exists, so the objects and addresses it made are its own. The settings are
// valid, as Validate checked them.
func (s *Settings) Preflight(inv *Inventory, owned bool) Findings { //nolint:revive // owned picks which checks apply, not a mode of one
	f := Findings{Errors: []string{}, Warnings: []string{}}
	s.checkNodesExist(inv, &f)
	checkNodeVersions(inv, &f)
	s.checkStorages(inv, &f)
	s.checkBridge(inv, &f)
	s.checkBuildPlace(inv, &f)
	// The VMs of an earlier run hold the memory, disks and addresses already.
	if !owned {
		s.checkMemory(inv, &f)
		s.checkDiskSpace(inv, &f)
		s.checkAddressesFree(inv, &f)
		s.checkNamesFree(inv, &f)
		s.checkVMIDs(inv, &f)
		s.checkWorkloadVMIDs(inv, &f)
	}
	if owned {
		checkNodeRoom(inv, &f, s.gainedVMs(inv.Placed))
	}
	s.checkAPIFamily(inv, &f)
	s.checkAPIReach(inv, &f)
	s.checkURLResolves(inv, &f)
	s.checkProxyResolves(inv, &f)
	s.checkISOStorageShared(inv, &f)
	s.warnPlacement(inv, &f)
	warnBackupsShareHost(s, inv, &f)
	s.warnHDD(inv, &f)
	s.warnRanges(inv, &f)
	// One storage holds several of the three choices, and each says the same of it.
	f.Errors, f.Warnings = uniqueLines(f.Errors), uniqueLines(f.Warnings)
	return f
}

// uniqueLines is the lines without a repeat, in the order they came.
func uniqueLines(lines []string) []string {
	seen := make(map[string]bool, len(lines))
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// checkAPIFamily refuses a Proxmox VE API address of a family the management cluster's nodes have
// no address in, which they could never reach. The installer picks an address Proxmox VE's own
// certificate lists, and on a dual-stack node that may be the IPv6 one alone.
func (s *Settings) checkAPIFamily(inv *Inventory, f *Findings) {
	u, err := url.Parse(inv.ProxmoxURL)
	if err != nil {
		return
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return
	}
	family, other := familyIPv4, familyIPv6
	if ip.Unmap().Is6() {
		family, other = familyIPv6, familyIPv4
	}
	if slices.Contains(s.Families(), family) {
		return
	}
	f.Errors = append(f.Errors, fmt.Sprintf("The management cluster's nodes have no %s address, so they cannot reach the Proxmox VE API at %s. Give them %s addresses, or move the appliance to an %s address or name of the API that its certificate lists: sh install.sh --upgrade --proxmox-url <URL>.", family, ip.Unmap(), family, other))
}

// checkAPIReach checks that the datacenter firewall, once on, still lets the appliance and the
// management cluster's nodes reach the Proxmox VE API. It cuts them off at once otherwise, and
// nothing can then create or manage a VM. The setup asks for no security groups, so a firewall that
// is off is left alone, as a cluster that turns it on is checked where it names its groups.
func (s *Settings) checkAPIReach(inv *Inventory, f *Findings) {
	if inv.APIReach == nil || !inv.APIReach.Enabled {
		return
	}
	if !inv.APIReach.Judges(inv.Route.Endpoints, inv.Route.Port) {
		f.Warnings = append(f.Warnings, pve.UnjudgedMessage)
		return
	}
	// Only addresses that reach the API count: the appliance's source towards each endpoint address,
	// and the nodes' addresses in the endpoint's families. A host name that resolves to both has
	// either used.
	addrs := slices.Clone(inv.Route.Sources)
	for _, text := range slices.Concat(s.NodeAddresses, s.NodeAddressesIPv6) {
		host, _, _ := strings.Cut(text, "/")
		ip, err := netip.ParseAddr(host)
		if err == nil && slices.ContainsFunc(inv.Route.Endpoints, func(e netip.Addr) bool { return e.Is4() == ip.Is4() }) {
			addrs = append(addrs, ip)
		}
	}
	addrs = slices.Compact(slices.SortedFunc(slices.Values(addrs), netip.Addr.Compare))
	r := inv.APIReach.Cut(addrs)
	if msg := pve.LockoutMessage(r.Cut); msg != "" {
		f.Errors = append(f.Errors, msg)
	}
	if msg := pve.UnsureMessage(r.Unsure); msg != "" {
		f.Warnings = append(f.Warnings, msg)
	}
}

// checkNodeVersions refuses an online node below the supported Proxmox VE major version. A node whose
// version is unknown is not judged.
func checkNodeVersions(inv *Inventory, f *Findings) {
	for _, n := range inv.Nodes {
		have := inv.NodeVersions[n.Node]
		if major := pve.MajorOf(have); n.Online && major > 0 && major < pve.MinMajor {
			f.Errors = append(f.Errors, fmt.Sprintf("Node %s runs Proxmox VE %s. Upgrade it to Proxmox VE %d first.", n.Node, have, pve.MinMajor))
		}
	}
}

func (s *Settings) checkNodesExist(inv *Inventory, f *Findings) {
	if inv.Nodes == nil {
		return
	}
	missing, offline := "Choose a node that exists.", "Start it, or choose another node."
	if inv.Placed != nil {
		missing, offline = "Choose the node that replaces it.", "Start it, or remove it from the Proxmox VE cluster to replace its management node."
	}
	for _, name := range s.Nodes {
		checkNodeExists(inv, f, name, missing, offline)
	}
}

// checkNodeExists reports whether the node is in the cluster and online, or adds the error with the
// fix for a missing node or for an offline one. A nil inventory of nodes passes.
func checkNodeExists(inv *Inventory, f *Findings, name, missingFix, offlineFix string) bool {
	if inv.Nodes == nil {
		return true
	}
	i := slices.IndexFunc(inv.Nodes, func(n pve.Node) bool { return n.Node == name })
	switch {
	case i < 0:
		f.Errors = append(f.Errors, fmt.Sprintf("Node %s is not in the Proxmox VE cluster. %s", name, missingFix))
	case inv.Nodes[i].Fault != "":
		f.Errors = append(f.Errors, fmt.Sprintf("Node %s is online but not answering through the cluster (%s). Run `pvecm updatecerts --force` on it, then restart pveproxy.", name, inv.Nodes[i].Fault))
	case !inv.Nodes[i].Online:
		f.Errors = append(f.Errors, fmt.Sprintf("Node %s is offline. %s", name, offlineFix))
	default:
		return true
	}
	return false
}

// checkStorages checks the three storages on every chosen node: present and enabled there, active,
// with the content type the module puts there, and room for the VM disks.
func (s *Settings) checkStorages(inv *Inventory, f *Findings) {
	if inv.Storages == nil {
		return
	}
	for _, c := range [...]struct{ name, content string }{
		{s.VMDatastore, "images"}, {s.ImageDatastore, "import"}, {s.BootstrapDatastore, "iso"},
	} {
		for _, node := range s.Nodes {
			checkStorageOn(inv, f, c.name, c.content, node, "choose another storage")
		}
	}
	// The clusters' nodes are not the settings' nodes, so a workload storage need only exist
	// somewhere and take disk images.
	for _, name := range s.WorkloadDatastores {
		var found, takes bool
		for i := range inv.Storages {
			if st := &inv.Storages[i]; st.Storage == name {
				found, takes = true, takes || slices.Contains(st.Content, "images")
			}
		}
		report := &f.Errors
		if slices.Contains(inv.SavedWorkload, name) {
			report = &f.Warnings
		}
		switch {
		case !found:
			*report = append(*report, fmt.Sprintf("Workload storage %s does not exist on any node, or you may not see it. Choose another storage under What clusters may use.", name))
		case !takes:
			*report = append(*report, fmt.Sprintf("Workload storage %s lacks the images content type. Add it under Datacenter, Storage, Edit, Content, or choose another storage.", name))
		}
	}
}

// checkISOStorageShared warns when the clusters' VM disks can sit on shared storage that a VM can
// move or restart from, but the cloud-init ISOs are on node-local storage. A cluster VM that Proxmox
// VE HA or a migration puts on another node then cannot find its ISO. The management VMs keep their
// own cloud-init drive on the VM storage and need neither this storage nor the image storage once
// created, so setup itself works and the finding is a warning. Cluster VMs may run on any node of
// the Proxmox VE cluster, so its nodes are counted, or the settings' nodes where it could not be read.
func (s *Settings) checkISOStorageShared(inv *Inventory, f *Findings) {
	nodes := len(inv.Nodes)
	if inv.Nodes == nil {
		nodes = len(s.Nodes)
	}
	if inv.Storages == nil || nodes < 2 {
		return
	}
	shared := func(name string) bool {
		return slices.ContainsFunc(inv.Storages, func(x pve.Storage) bool { return x.Storage == name && x.Shared })
	}
	if shared(s.BootstrapDatastore) || !slices.ContainsFunc(inv.Storages, func(x pve.Storage) bool { return x.Storage == s.BootstrapDatastore }) {
		return
	}
	disks := slices.Concat([]string{s.VMDatastore}, s.WorkloadDatastores)
	i := slices.IndexFunc(disks, shared)
	if i < 0 {
		return
	}
	f.Warnings = append(f.Warnings, fmt.Sprintf("The cloud-init images are on storage %s, which is local to a node, while disks are on shared storage %s. A cluster VM that restarts or migrates to another node cannot find its ISO. Choose a shared storage with the iso content type as Cloud-init images.", s.BootstrapDatastore, disks[i]))
}

// SameHostWarning is the warning that one Proxmox VE node's loss can take every backup. Setup,
// Administration, Health and the CLI say it in these words.
const SameHostWarning = "Losing one Proxmox VE node can lose every backup. Add a bucket target."

// warnBackupsShareHost warns when the backup volume sits on a node's own storage, or in a cluster of
// one node, and no bucket target holds the snapshots. It stays quiet while the storage is unread.
func warnBackupsShareHost(s *Settings, inv *Inventory, f *Findings) {
	if len(s.BackupTargets) > 0 || len(inv.Nodes) == 0 || !slices.ContainsFunc(inv.Storages, func(x pve.Storage) bool { return x.Storage == s.VMDatastore }) {
		return
	}
	if len(inv.Nodes) < 2 || !slices.ContainsFunc(inv.Storages, func(x pve.Storage) bool { return x.Storage == s.VMDatastore && x.Shared }) {
		f.Warnings = append(f.Warnings, SameHostWarning)
	}
}

// warnHDD warns when the management VMs' datastore sits on hard disks alone on a node that carries
// one, since etcd times out there.
func (s *Settings) warnHDD(inv *Inventory, f *Findings) {
	var nodes []string
	carrying := s.vmsOn()
	for _, n := range s.Nodes {
		if carrying[n] > 0 && inv.HDDOnly[n][s.VMDatastore] {
			nodes = append(nodes, n)
		}
	}
	if len(nodes) > 0 {
		f.Warnings = append(f.Warnings, fmt.Sprintf("Storage %s sits on hard disks on %s. etcd needs SSD or NVMe, so installs may time out. Choose SSD-backed storage.", s.VMDatastore, strings.Join(nodes, ", ")))
	}
}

// checkStorageOn checks one storage on one node: enabled there, active and with the content type.
// fix ends the message of a missing or inactive one.
func checkStorageOn(inv *Inventory, f *Findings, name, content, node, fix string) {
	st := slices.IndexFunc(inv.Storages, func(x pve.Storage) bool { return x.Storage == name && x.Node == node })
	switch {
	case st < 0:
		f.Errors = append(f.Errors, fmt.Sprintf("Storage %s is not enabled on node %s. Enable it there under Datacenter, Storage, Edit, Nodes, or %s.", name, node, fix))
	case !inv.Storages[st].Active:
		f.Errors = append(f.Errors, fmt.Sprintf("Storage %s is not active on node %s. Check its connection there, or %s.", name, node, fix))
	case !slices.Contains(inv.Storages[st].Content, content):
		f.Errors = append(f.Errors, fmt.Sprintf("Storage %s on node %s lacks the %s content type. Add it under Datacenter, Storage, Edit, Content.", name, node, content))
	}
}

// checkDiskSpace checks each node's VM disks fit in the VM storage. A shared storage holds the
// disks of every node at once, so it is checked against all of them.
func (s *Settings) checkDiskSpace(inv *Inventory, f *Findings) {
	vms := s.vmsOn()
	for _, node := range s.Nodes {
		i := slices.IndexFunc(inv.Storages, func(x pve.Storage) bool { return x.Storage == s.VMDatastore && x.Node == node })
		if i < 0 || !inv.Storages[i].Active {
			continue
		}
		st := inv.Storages[i]
		count := vms[node]
		where := " on " + node
		if st.Shared {
			count = s.NodeCount()
			where = ", shared by every node,"
		}
		if need := int64(count) * vmDiskGiB * gib; st.Avail < need {
			diskShortage(&st, fmt.Sprintf("has %s free%s for %s of disks.", freeSize(st.Avail), where, size(need)), f)
		}
		if st.Shared {
			return
		}
	}
}

// diskShortage says that the disks do not fit in the free space. Where the storage takes space as
// the guests write, Proxmox VE allows that, so it is a warning. Where it takes it at once, or where
// Proxmox VE did not say, the run would fail or may.
func diskShortage(st *pve.Storage, has string, f *Findings) {
	switch thin, known := st.AllocatesOnWrite(); {
	case !known:
		f.Warnings = append(f.Warnings, fmt.Sprintf("Storage %s %s Proxmox VE did not say whether it reserves the space.", st.Storage, has))
	case thin:
		f.Warnings = append(f.Warnings, fmt.Sprintf("Storage %s (%s) %s Writes fail once it fills.", st.Storage, st.Type, has))
	default:
		f.Errors = append(f.Errors, fmt.Sprintf("Storage %s %s Free space there, or choose another storage.", st.Storage, has))
	}
}

// checkBridge holds every bridge to the zone Proxmox VE has it in, since the module grants SDN.Use
// in the zone the settings name, and checks that each management node carries the management one.
func (s *Settings) checkBridge(inv *Inventory, f *Findings) {
	for i, ref := range append([]string{s.Bridge}, s.WorkloadBridges...) {
		z, n := pve.SplitBridge(ref)
		network, known := inv.Networks[n]
		if !known {
			continue
		}
		switch network.Zone {
		case z:
		case pve.LocalZone:
			// Proxmox VE answers alike for a VNet that does not exist and one the user may not see.
			f.Errors = append(f.Errors, fmt.Sprintf("Bridge %s: Proxmox VE shows you no VNet %s. A node's own bridge is written as %s.", ref, n, n))
		default:
			f.Errors = append(f.Errors, fmt.Sprintf("Bridge %s is in zone %s. Write it as %s/%s.", ref, network.Zone, network.Zone, n))
		}
		if i == 0 && s.VLAN != nil && *s.VLAN > 0 && network.TagsTraffic() {
			f.Errors = append(f.Errors, pve.VLANOnTaggedNetwork(n))
		}
	}
	if _, name := pve.SplitBridge(s.Bridge); len(s.Nodes) > 1 && inv.Networks[name].ZoneType == "simple" {
		f.Errors = append(f.Errors, fmt.Sprintf("VNet %s is in a simple zone, which does not connect nodes. Use a VLAN, VXLAN or EVPN zone, or choose one Proxmox VE node.", name))
	}
	for _, node := range s.Nodes {
		checkBridgeOn(inv, f, s.Bridge, node, "choose another bridge")
		s.checkMTUOn(inv, f, node)
	}
}

// checkMTUOn refuses an interface MTU above the management bridge's on the node: its larger frames
// never pass. A bridge whose MTU Proxmox VE did not say, such as a VNet in a zone without one, passes.
func (s *Settings) checkMTUOn(inv *Inventory, f *Findings, node string) {
	if s.MTU == 0 {
		return
	}
	i := slices.IndexFunc(inv.Bridges[node], func(b pve.Bridge) bool { return b.Ref() == s.Bridge })
	if i < 0 {
		return
	}
	if mtu := inv.Bridges[node][i].MTU; mtu > 0 && s.MTU > mtu {
		f.Errors = append(f.Errors, fmt.Sprintf("Bridge %s has MTU %d on node %s. Use %d or less, or raise the bridge's MTU.", s.Bridge, mtu, node, mtu))
	}
}

// checkBridgeOn checks that the node carries the bridge, a VNet as zone/vnet. fix ends the message
// of a missing one.
func checkBridgeOn(inv *Inventory, f *Findings, ref, node, fix string) {
	zone, name := pve.SplitBridge(ref)
	bridges, known := inv.Bridges[node]
	if !known || slices.ContainsFunc(bridges, func(b pve.Bridge) bool { return b.Bridge == name }) {
		return
	}
	if zone == pve.LocalZone {
		f.Errors = append(f.Errors, fmt.Sprintf("Node %s has no bridge %s. Create it under %s, System, Network, or %s.", node, name, node, fix))
		return
	}
	// A VNet the user may not read is missing from every node, and Proxmox VE judges it at the clone.
	if network, readable := inv.Networks[name]; readable {
		if network.Unapplied {
			f.Errors = append(f.Errors, fmt.Sprintf("VNet %s is saved but not applied. Apply the SDN configuration in Proxmox VE first.", name))
			return
		}
		f.Errors = append(f.Errors, fmt.Sprintf("Node %s does not carry VNet %s. Add the node to zone %s, or %s.", node, name, zone, fix))
	}
}

// buildPlace is where the weekly template build runs: the node and the storage for the template
// disks, each defaulting as the module has it.
func (s *Settings) buildPlace() buildSite {
	r := s.TemplateRefresh
	if r == nil {
		r = &TemplateRefresh{}
	}
	site := buildSite{node: r.Node, storage: r.Storage}
	if site.node == "" && len(s.Nodes) > 0 {
		site.node = s.Nodes[0]
	}
	if site.storage == "" && len(s.WorkloadDatastores) > 0 {
		site.storage = s.WorkloadDatastores[0]
	}
	return site
}

// buildSite is a node with the storage the template build uses on it.
type buildSite struct{ node, storage string }

// checkBuildPlace checks that the build node exists and is online, and that it carries the build
// storage. The VM that builds a node image gets no disk otherwise.
func (s *Settings) checkBuildPlace(inv *Inventory, f *Findings) {
	if !s.RefreshesTemplates() {
		return
	}
	site := s.buildPlace()
	if site.node == "" {
		return
	}
	if !checkNodeExists(inv, f, site.node, "Set the template build node to one that exists, or leave it empty.", "Start it, or set another template build node.") {
		return
	}
	if inv.Storages != nil && site.storage != "" {
		checkStorageOn(inv, f, site.storage, "images", site.node, "set another template build storage or node")
	}
}

func (s *Settings) checkMemory(inv *Inventory, f *Findings) {
	checkNodeRoom(inv, f, s.vmsOn())
}

// checkNodeRoom checks that each node has the memory for the management VMs it is to hold.
func checkNodeRoom(inv *Inventory, f *Findings, vms map[string]int) {
	for node, count := range vms {
		i := slices.IndexFunc(inv.Nodes, func(n pve.Node) bool { return n.Node == node })
		if i < 0 || inv.Nodes[i].MaxMemory == 0 {
			continue
		}
		free, need := inv.Nodes[i].MaxMemory-inv.Nodes[i].Memory, int64(count)*vmMemoryMiB*mib
		if free < need {
			verb := "need"
			if count == 1 {
				verb = "needs"
			}
			f.Errors = append(f.Errors, fmt.Sprintf("Node %s has %s memory free, and its %s %s %s. Free memory there, or add nodes.", node, freeSize(free), plural(count, "management VM"), verb, size(need)))
		}
	}
}

func (s *Settings) checkAddressesFree(inv *Inventory, f *Findings) {
	nodes := slices.Concat(s.NodeAddresses, s.NodeAddressesIPv6)
	addrs := make([]string, 1, 1+len(nodes))
	addrs[0] = s.APIAddress
	for _, a := range nodes {
		ip, _, _ := strings.Cut(a, "/")
		addrs = append(addrs, ip)
	}
	for _, a := range addrs {
		if ip, err := netip.ParseAddr(a); err == nil && inv.Answering[ip] {
			f.Errors = append(f.Errors, fmt.Sprintf("Address %s already answers to ping or a connection. Choose an address nothing uses.", a))
		}
	}
}

// checkVMIDs checks the range the management VMs' IDs are drawn from still holds a free ID for each
// of them. A running management cluster keeps the IDs it has, so this is left out for it.
func (s *Settings) checkVMIDs(inv *Inventory, f *Findings) {
	if inv.UsedVMIDs == nil {
		return
	}
	need := s.NodeCount()
	r := ChooseVMIDRange(inv.NextID, need)
	if free := r.Free(inv.UsedVMIDs); free < need {
		f.Errors = append(f.Errors, fmt.Sprintf("VM IDs %d to %d, the range Proxmox VE offers new VMs from, have %s free, and the management cluster needs %d. Widen next-id under Datacenter, Options.", r.Start, r.End-1, plural(max(free, 0), "ID"), need))
	}
}

// checkWorkloadVMIDs refuses a site VM ID range that overlaps the range the management VMs' IDs are
// drawn from, since a management VM could take an ID the clusters' VMs or the templates are meant for.
func (s *Settings) checkWorkloadVMIDs(inv *Inventory, f *Findings) {
	w := s.WorkloadVMIDRange
	if w == nil {
		return
	}
	r := ChooseVMIDRange(inv.NextID, s.NodeCount())
	if w.Start < int64(r.End) && w.End >= int64(r.Start) {
		f.Errors = append(f.Errors, fmt.Sprintf("VM ID range %s overlaps %d to %d, where the management VMs' IDs are drawn from. Choose IDs outside it, such as 100000-100999.", w, r.Start, r.End-1))
	}
}

// ManagementRunsMessage is what a setup says where a management cluster runs already. Its pools,
// roles and users are in use, so nothing here may be removed.
const ManagementRunsMessage = "A Kubehenge management cluster already runs here. Do not remove it or anything it uses. Restore it with Restore export in the setup, or with: kubehenge appliance import <file>"

func (s *Settings) checkNamesFree(inv *Inventory, f *Findings) {
	if inv.ManagementRuns {
		f.Errors = append(f.Errors, ManagementRunsMessage)
		return
	}
	made := s.moduleNames()
	for _, c := range [...]struct {
		kind, where string
		names       []string
		have        map[string]bool
	}{
		{"Pool", "Datacenter, Permissions, Pools", made.pools, inv.Pools},
		{"Role", "Datacenter, Permissions, Roles", made.roles, inv.Roles},
		{"User", "Datacenter, Permissions, Users", made.users, inv.Users},
		{"Group", "Datacenter, Permissions, Groups", made.groups, inv.Groups},
	} {
		for _, n := range c.names {
			if c.have[n] {
				f.Errors = append(f.Errors, fmt.Sprintf("%s %s exists in Proxmox VE already, and the setup would fail making it. One Proxmox VE cluster holds one Kubehenge install. Remove it under %s if it is a leftover.", c.kind, n, c.where))
			}
		}
	}
}

// warnPlacement warns of what works but weakens the cluster: VMs sharing a node, and an API address
// that is one node's, which every cluster then depends on.
func (s *Settings) warnPlacement(inv *Inventory, f *Findings) {
	if n := s.NodeCount(); n > 1 && len(s.Nodes) < n {
		f.Warnings = append(f.Warnings, fmt.Sprintf("%s share %s. One node failing then takes more than one etcd member down. Choose %s to survive a node failure.", plural(n, "management VM"), plural(len(s.Nodes), "Proxmox VE node"), plural(n, "node")))
	}
	u, err := url.Parse(inv.ProxmoxURL)
	if err != nil || u.Hostname() == "" {
		return
	}
	host := u.Hostname()
	ip, _ := netip.ParseAddr(host)
	for node, addrs := range inv.NodeAddresses {
		if host == node || (ip.IsValid() && slices.Contains(addrs, ip)) {
			f.Warnings = append(f.Warnings, fmt.Sprintf("The Proxmox VE address %s is node %s alone. Every cluster stops managing VMs while that node is down. Use a name or address that reaches any node.", host, node))
			return
		}
	}
}

// warnRanges warns when the pod or service range overlaps a network a node's bridge sits on, or a
// node's own address, which pods could then not reach. It also reports the ranges the run will use.
func (s *Settings) warnRanges(inv *Inventory, f *Findings) {
	ranges, err := s.ranges()
	if err != nil {
		return
	}
	f.PodRanges, f.ServiceRanges = ranges.pods, ranges.services
	places := networkPlaces(inv)
	for _, r := range [...]struct {
		label  string
		ranges []string
	}{{"pod", ranges.pods}, {"service", ranges.services}} {
		for _, c := range r.ranges {
			prefix, err := netip.ParsePrefix(c)
			if err != nil {
				continue
			}
			seen := map[string]bool{}
			for _, p := range places {
				if prefix.Overlaps(p.prefix) && !seen[p.what] {
					seen[p.what] = true
					f.Warnings = append(f.Warnings, fmt.Sprintf("The %s range %s overlaps %s. Pods could not reach hosts there. Choose another range under Advanced.", r.label, c, p.what))
				}
			}
		}
	}
}

// place is somewhere on the network that pods could not reach from inside an overlapping range.
type place struct {
	prefix netip.Prefix
	what   string
}

// networkPlaces are the networks, gateways and addresses of the nodes' bridges and the nodes
// themselves.
func networkPlaces(inv *Inventory) []place {
	var places []place
	for _, node := range slices.Sorted(maps.Keys(inv.Bridges)) {
		for i := range inv.Bridges[node] {
			b := &inv.Bridges[node][i]
			for _, net := range [...][2]string{{b.CIDR, b.Gateway}, {b.CIDR6, b.Gateway6}} {
				if p, err := netip.ParsePrefix(net[0]); err == nil {
					places = append(places, place{p.Masked(), fmt.Sprintf("the network %s on bridge %s of node %s", p.Masked(), b.Bridge, node)})
				}
				if g, err := netip.ParseAddr(net[1]); err == nil {
					places = append(places, place{netip.PrefixFrom(g, g.BitLen()), fmt.Sprintf("the gateway %s of bridge %s on node %s", g, b.Bridge, node)})
				}
			}
		}
	}
	for _, node := range slices.Sorted(maps.Keys(inv.NodeAddresses)) {
		for _, a := range inv.NodeAddresses[node] {
			places = append(places, place{netip.PrefixFrom(a, a.BitLen()), fmt.Sprintf("the address %s of node %s", a, node)})
		}
	}
	return places
}

// plural is "1 node" or "3 nodes", with the noun in its singular form.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// freeSize is size rounded down, so that too little free never reads as enough.
func freeSize(b int64) string {
	if b < gib {
		return size(b)
	}
	const tenths = 10
	return fmt.Sprintf("%.1f GiB", float64(b*tenths/gib)/tenths)
}

// size is a byte count in GiB with one decimal, or MiB below one GiB.
func size(b int64) string {
	if b < gib {
		return fmt.Sprintf("%d MiB", b/mib)
	}
	return fmt.Sprintf("%.1f GiB", float64(b)/float64(gib))
}
