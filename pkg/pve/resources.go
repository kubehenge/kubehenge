package pve

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// The wait between asks after a task starts at firstTaskPoll and grows by taskPollGrowth each
	// time, up to lastTaskPoll.
	firstTaskPoll  = 100 * time.Millisecond
	lastTaskPoll   = 2 * time.Second
	taskPollGrowth = 2
)

// Realm is a Proxmox VE authentication realm users sign in through.
type Realm struct {
	Realm   string `json:"realm"`
	Type    string `json:"type"`
	Comment string `json:"comment,omitempty"`
	Default bool   `json:"default,omitempty"`
}

// Storage is a storage on one node, as the user sees it.
type Storage struct {
	Storage string   `json:"storage"`
	Node    string   `json:"node"`
	Shared  bool     `json:"shared"`
	Content []string `json:"content"`
	// Active tells whether Proxmox VE reports the storage as available on the node, which an offline
	// NFS or CIFS share is not.
	Active bool `json:"active"`
	// Type is the storage plugin, such as lvm, lvmthin, zfspool, rbd, dir or nfs.
	Type string `json:"type,omitempty"`
	// Backing is the LVM volume group or ZFS pool the storage sits on. Empty for other types, and
	// where the user may not read the storage configuration.
	Backing string `json:"backing,omitempty"`
	// Sparse tells whether a ZFS pool allocates a disk's space on write. Nil where Proxmox VE did not
	// say, which the user's privileges can cause.
	Sparse *bool `json:"sparse,omitempty"`
	// Preallocation is how a storage that keeps files lays out a new disk: off, metadata, falloc or
	// full. Empty is Proxmox VE's default, off.
	Preallocation string `json:"preallocation,omitempty"`
	// Avail and Total are bytes. They are zero when the storage is not active on the node.
	Avail int64 `json:"avail"`
	Total int64 `json:"total"`
}

// Node is a Proxmox VE node as the user sees it.
type Node struct {
	Node string `json:"node"`
	// Online is set only for a node that is a cluster member and answers calls forwarded to it.
	Online bool `json:"online"`
	// Fault says why a node that is a cluster member does not answer them, as Reason words it. It is
	// empty for every other node. Such a node is up and runs its VMs: it is not Offline.
	Fault string `json:"fault,omitempty"`
	// Memory is what the node uses and MaxMemory what it has, in bytes, 0 where Proxmox VE does not
	// say, as for a node that is down.
	Memory    int64 `json:"memory,omitempty"`
	MaxMemory int64 `json:"maxMemory,omitempty"`
}

// Offline is whether Proxmox VE itself lists the node as down. A node that failed only a forwarded
// call is not offline.
func (n *Node) Offline() bool { return !n.Online && n.Fault == "" }

// Bridge is a Linux or Open vSwitch bridge on a node.
type Bridge struct {
	Bridge    string `json:"bridge"`
	Node      string `json:"node"`
	VLANAware bool   `json:"vlanAware"`
	Comment   string `json:"comment,omitempty"`
	// CIDR and Gateway are the node's own IPv4 address on the bridge and its gateway, where it has them.
	CIDR    string `json:"cidr,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	// CIDR6 and Gateway6 are the same for IPv6.
	CIDR6    string `json:"cidr6,omitempty"`
	Gateway6 string `json:"gateway6,omitempty"`
	// MTU is the bridge's, else its smallest port's, else 1500: a node's interface on it takes no more.
	// A VNet has its zone's, and 0 where the zone sets none or the user may not read it.
	MTU int `json:"mtu,omitempty"`
	// Zone is the SDN zone of a VNet. A node's own bridge has none and sits in LocalZone.
	Zone string `json:"zone,omitempty"`
	// ZoneType is the type of the VNet's zone: simple, vlan, qinq, vxlan or evpn. Empty where the
	// user may not read the zone.
	ZoneType string `json:"zoneType,omitempty"`
	// Alias is the VNet's display name, which Proxmox VE's interface shows beside its ID.
	Alias string `json:"alias,omitempty"`
}

// LocalZone is the SDN zone of the bridges in a node's network configuration.
const LocalZone = "localnetwork"

// Ref is how a bridge is written in settings and in the management-cluster module: a VNet as
// zone/vnet, a node's bridge as its name.
func (b *Bridge) Ref() string {
	if b.Zone == "" {
		return b.Bridge
	}
	return b.Zone + "/" + b.Bridge
}

// InZone is the zone Proxmox VE checks SDN.Use in for the bridge.
func (b *Bridge) InZone() string {
	if b.Zone == "" {
		return LocalZone
	}
	return b.Zone
}

// SplitBridge splits a bridge reference into its zone and the name a VM's network device takes.
func SplitBridge(ref string) (string, string) {
	if zone, name, ok := strings.Cut(ref, "/"); ok {
		return zone, name
	}
	return LocalZone, ref
}

// Network is where Proxmox VE checks the use of a bridge or VNet, and whether the VNet tags its
// traffic already.
type Network struct {
	Zone string
	// ZoneType is empty for a node's bridge and where the user may not read the zone.
	ZoneType  string
	VLANAware bool
	// Unapplied is a VNet saved but not applied: no VM can attach to it yet.
	Unapplied bool
}

// TagsTraffic tells whether the network puts every frame in a VLAN of its own, so that a VLAN tag on
// a VM's device would add a second one. A VLAN-aware VNet leaves the tag to the device. A QinQ
// zone tags like a VLAN zone.
func (n Network) TagsTraffic() bool {
	return (n.ZoneType == "vlan" || n.ZoneType == "qinq") && !n.VLANAware
}

// VLANOnTaggedNetwork is the refusal of a VLAN tag on a VNet whose zone tags its traffic already.
func VLANOnTaggedNetwork(vnet string) string {
	return "VNet " + vnet + " is in a VLAN zone and tags already. Leave the VLAN tag empty."
}

// flag is a Proxmox VE boolean, which its API writes as 1 or true, and pvesh at times as "1".
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = s == "1" || s == "true"
	return nil
}

// defaultBridgeMTU is what a Linux bridge has where neither it nor its ports list an MTU.
const defaultBridgeMTU = 1500

// vxlanZoneMTU is what a VXLAN or EVPN zone gives its VNets where it sets no MTU.
const vxlanZoneMTU = 1450

// ZoneMTU is the MTU a VNet has in a zone of this kind that sets mtu, or 0 where it is not known.
func ZoneMTU(kind string, mtu int) int {
	if mtu == 0 && (kind == "vxlan" || kind == "evpn") {
		return vxlanZoneMTU
	}
	return mtu
}

// NetworkIface is the part of a node's network list that decides a bridge's MTU.
type NetworkIface struct {
	Iface       string `json:"iface"`
	Type        string `json:"type"`
	BridgePorts string `json:"bridge_ports"`
	MTU         number `json:"mtu"`
}

// BridgeMTUs is the MTU of each bridge in a node's unfiltered network list. A Linux bridge that
// lists none takes the smallest of its ports' (the kernel adjusts it as ports join, and ifupdown2
// does not set one), 1500 for a port that lists none. An Open vSwitch bridge has 1500.
func BridgeMTUs(ifaces []NetworkIface) map[string]int {
	listed := make(map[string]int, len(ifaces))
	for _, i := range ifaces {
		listed[i.Iface] = int(i.MTU)
	}
	out := map[string]int{}
	for _, b := range ifaces {
		if b.Type != "bridge" && b.Type != "OVSBridge" {
			continue
		}
		mtu := int(b.MTU)
		if mtu == 0 && b.Type == "bridge" {
			for p := range strings.FieldsSeq(b.BridgePorts) {
				if m := cmp.Or(listed[p], defaultBridgeMTU); mtu == 0 || m < mtu {
					mtu = m
				}
			}
		}
		out[b.Iface] = cmp.Or(mtu, defaultBridgeMTU)
	}
	return out
}

// number reads a number Proxmox VE sends as a string or as a number.
type number int

func (n *number) UnmarshalJSON(raw []byte) error {
	v, err := strconv.Atoi(strings.Trim(string(raw), `"`))
	if err != nil {
		return fmt.Errorf("reading %s as a number: %w", raw, err)
	}
	*n = number(v)
	return nil
}

// HARule is an enabled node-affinity rule of Proxmox VE's HA: the nodes its resources keep to, or
// for a negative rule keep off.
type HARule struct {
	Rule    string `json:"rule"`
	Comment string `json:"comment,omitempty"`
	// Nodes are the rule's nodes, without the priorities Proxmox VE ranks them by.
	Nodes    []string `json:"nodes"`
	Negative bool     `json:"negative,omitempty"`
	// Strict rules keep their resources to the nodes even when none of them is up.
	Strict bool `json:"strict,omitempty"`
}

// Member is a guest in a pool.
type Member struct {
	VMID int    `json:"vmid"`
	Node string `json:"node"`
	Type string `json:"type"`
	Name string `json:"name"`
	// Template is 1 for a VM template.
	Template int `json:"template"`
	// Tags are separated by semicolons, as Proxmox VE stores them. Templates reads them, PoolMembers
	// cannot.
	Tags string `json:"tags"`
	// Status is running or stopped, or StatusUnknown while its node is not online. CPU is the share
	// of its cores in use, from 0 to 1. Memory is in bytes, uptime in seconds. Proxmox VE lists them
	// with a pool's members, from its nodes' last broadcast.
	Status string  `json:"status"`
	CPU    float64 `json:"cpu"`
	Cores  float64 `json:"maxcpu"`
	Memory int64   `json:"mem"`
	MaxMem int64   `json:"maxmem"`
	Uptime int64   `json:"uptime"`
	// MaxDisk is the size of the boot disk in bytes. Proxmox VE does not tell how full a VM's is.
	MaxDisk int64 `json:"maxdisk"`
	// Pool is set by VMs, which lists every pool's guests.
	Pool string `json:"pool"`
	// Down is set by Templates on a member whose node is not online. Its configuration cannot be
	// read then, so its name and whether it is a template may be missing.
	Down bool `json:"-"`
	// Unread is set by Templates on a Kubehenge VM whose configuration could not be read.
	Unread bool `json:"-"`
	// Notes is a template's description, which Templates reads from its configuration.
	Notes string `json:"-"`
}

// StatusUnknown is the status the cluster's resource view gives a VM whose node is not online.
const StatusUnknown = "unknown"

// NodeUnreachable tells whether err is pveproxy's answer when it cannot reach the node a call is
// forwarded to: 595 for a refused or lost connection, 596 for a failed handshake. It answers so
// for a node that went down after the resource view last showed it online.
func NodeUnreachable(err error) bool {
	apiErr, ok := errors.AsType[*APIError](err)
	return ok && (strings.HasPrefix(apiErr.Status, "595") || strings.HasPrefix(apiErr.Status, "596"))
}

// StaleDigest reports whether Proxmox VE refused a write because what it covers changed since the
// digest was read.
func StaleDigest(err error) bool {
	return err != nil && strings.Contains(err.Error(), "by other user")
}

func hasTag(tags, tag string) bool {
	return slices.Contains(strings.Split(tags, ";"), tag)
}

// LoadPoint is a VM's average CPU load over one step of Proxmox VE's round-robin data, the share of
// its cores in use from 0 to 1. It is nil where the VM did not run.
type LoadPoint struct {
	Time int64    `json:"time"`
	CPU  *float64 `json:"cpu"`
}

// VMLoad reads a VM's CPU load over the last hour, a point a minute, as Proxmox VE keeps it.
func (a *Accounts) VMLoad(ctx context.Context, t *Ticket, node string, vmid int) ([]LoadPoint, error) {
	var points []LoadPoint
	path := fmt.Sprintf("/nodes/%s/qemu/%d/rrddata?timeframe=hour&cf=AVERAGE", url.PathEscape(node), vmid)
	if err := a.get(ctx, t, path, &points); err != nil {
		return nil, err
	}
	return points, nil
}

// Realms lists the realms, as Proxmox VE shows them to anyone before sign-in.
func (a *Accounts) Realms(ctx context.Context) ([]Realm, error) {
	req, err := a.newRequest(ctx, http.MethodGet, "/access/domains", http.NoBody)
	if err != nil {
		return nil, err
	}
	var res []struct {
		Realm   string `json:"realm"`
		Type    string `json:"type"`
		Comment string `json:"comment"`
		Default int    `json:"default"`
	}
	if err := a.do(req, &res); err != nil {
		return nil, err
	}
	realms := make([]Realm, 0, len(res))
	for _, r := range res {
		realms = append(realms, Realm{Realm: r.Realm, Type: r.Type, Comment: r.Comment, Default: r.Default != 0})
	}
	// Proxmox VE lists them in its hash order, which changes from one call to the next.
	slices.SortFunc(realms, func(x, y Realm) int { return strings.Compare(x.Realm, y.Realm) })
	return realms, nil
}

// The storage plugins that sit on local disks.
const (
	storageLVM     = "lvm"
	storageLVMThin = "lvmthin"
	storageZFSPool = "zfspool"
)

// isZFS is a storage plugin that makes a ZFS volume per disk, which holds its space back unless the
// storage is sparse.
func isZFS(plugin string) bool { return plugin == storageZFSPool || plugin == "zfs" }

// AllocatesOnWrite tells whether a disk takes its space as the guest writes, which Proxmox VE lets
// exceed the free space. LVM-thin and Ceph RBD always do. A ZFS volume does when the storage is
// sparse, and otherwise reserves its whole size. Thick LVM reserves it too. On storage that keeps
// files, qemu-img makes a sparse file, unless the storage's preallocation is falloc or full.
// The second result is false where Proxmox VE did not say which type the storage is, or whether a
// ZFS storage is sparse, and the first is then meaningless.
func (s *Storage) AllocatesOnWrite() (bool, bool) {
	switch {
	case s.Type == storageLVMThin || s.Type == "rbd":
		return true, true
	case isZFS(s.Type):
		if s.Sparse == nil {
			return false, false
		}
		return *s.Sparse, true
	case s.Type == storageLVM:
		return false, true
	case s.Type == "":
		return false, false
	default:
		return s.Preallocation != "falloc" && s.Preallocation != "full", true
	}
}

// StorageResourcesPath lists the storages of every node, as StorageResource.
const StorageResourcesPath = "/cluster/resources?type=storage"

// StorageConfigPath lists the storage configuration, as StorageConfig.
const StorageConfigPath = "/storage"

// StorageResource is one storage on one node, as the cluster's resources list it.
type StorageResource struct {
	Storage string `json:"storage"`
	Node    string `json:"node"`
	Shared  int    `json:"shared"`
	Content string `json:"content"`
	Type    string `json:"plugintype"`
	Disk    int64  `json:"disk"`
	MaxDisk int64  `json:"maxdisk"`
	Status  string `json:"status"`
}

// StorageConfig is what the storage configuration says of how a storage allocates, which the
// cluster's resources leave out.
type StorageConfig struct {
	Storage       string `json:"storage"`
	VGName        string `json:"vgname"`
	Pool          string `json:"pool"`
	Sparse        any    `json:"sparse"`
	Preallocation string `json:"preallocation"`
}

// sparse reads the sparse option, which Proxmox VE gives as a number, a boolean or a string, and
// leaves out of a pool that never set it, which means thick.
func (c *StorageConfig) sparse() bool {
	switch v := c.Sparse.(type) {
	case float64:
		return v != 0
	case bool:
		return v
	case string:
		return v == "1" || v == "true"
	}
	return false
}

// StoragesOf joins the storages' resources and their configuration, which the interface and the
// controller read with their own credentials. Configuration that could not be read is nil, and
// leaves whether a storage allocates on write unknown where its type alone does not tell.
func StoragesOf(res []StorageResource, configs []StorageConfig) []Storage {
	byName := make(map[string]*StorageConfig, len(configs))
	for i := range configs {
		byName[configs[i].Storage] = &configs[i]
	}
	storages := make([]Storage, 0, len(res))
	for _, r := range res {
		s := Storage{Storage: r.Storage, Node: r.Node, Shared: r.Shared != 0, Content: strings.Split(r.Content, ","), Type: r.Type}
		if c, ok := byName[r.Storage]; ok {
			s.Preallocation = c.Preallocation
			switch r.Type {
			case storageLVM, storageLVMThin:
				s.Backing = c.VGName
			case storageZFSPool:
				s.Backing, _, _ = strings.Cut(c.Pool, "/")
			}
			if isZFS(r.Type) {
				sparse := c.sparse()
				s.Sparse = &sparse
			}
		}
		if r.Status == "available" {
			s.Active = true
			s.Avail, s.Total = r.MaxDisk-r.Disk, r.MaxDisk
		}
		storages = append(storages, s)
	}
	return storages
}

// FreeOn is the free space of a storage on the nodes named, once where it is shared and one of them
// has it, and whether it
// reserves a disk's whole size there. The space is -1 where none of the nodes reports it. A storage
// whose way of allocating is not known counts as one that does not reserve.
func FreeOn(storages []Storage, name string, nodes []string) (int64, bool) {
	free, thick, seen := int64(0), true, false
	for i := range storages {
		st := &storages[i]
		if st.Storage != name || st.Total == 0 || !slices.Contains(nodes, st.Node) {
			continue
		}
		onWrite, known := st.AllocatesOnWrite()
		thick = thick && known && !onWrite
		if st.Shared {
			return st.Avail, thick
		}
		free += st.Avail
		seen = true
	}
	if !seen {
		return -1, false
	}
	return free, thick
}

// Storages lists the storages on every node the user may see, with the content types each takes.
func (a *Accounts) Storages(ctx context.Context, t *Ticket) ([]Storage, error) {
	var res []StorageResource
	if err := a.get(ctx, t, StorageResourcesPath, &res); err != nil {
		return nil, err
	}
	var configs []StorageConfig
	// A read that fails, as for a user without the right to it, leaves the configuration unknown.
	if err := a.get(ctx, t, StorageConfigPath, &configs); err != nil {
		configs = nil
	}
	return StoragesOf(res, configs), nil
}

// ClusterMembersPath is the cluster's own list of members. Proxmox VE's `src/PVE/API2/ClusterConfig.pm`
// registers it as `nodes`, checks `Sys.Audit` on `/`, and builds it from the nodelist of
// `corosync.conf`. `pvecm delnode` takes a node out of that list, while its VMs stay in the
// resource list until their configuration files are removed.
const ClusterMembersPath = "/cluster/config/nodes"

// ClusterMembers lists the nodes of the Proxmox VE cluster. A node outside a cluster has none, which
// proves nothing about any node. Reading it needs Sys.Audit on /, and a user without it gets
// ErrForbidden.
func (a *Accounts) ClusterMembers(ctx context.Context, t *Ticket) ([]string, error) {
	var res []struct {
		Node string `json:"node"`
	}
	if err := a.get(ctx, t, ClusterMembersPath, &res); err != nil {
		return nil, err
	}
	members := make([]string, len(res))
	for i, m := range res {
		members[i] = m.Node
	}
	return members, nil
}

// Nodes lists the nodes the user may see.
func (a *Accounts) Nodes(ctx context.Context, t *Ticket) ([]Node, error) {
	var res []struct {
		Node   string `json:"node"`
		Status string `json:"status"`
		Mem    int64  `json:"mem"`
		MaxMem int64  `json:"maxmem"`
	}
	if err := a.get(ctx, t, "/cluster/resources?type=node", &res); err != nil {
		return nil, err
	}
	nodes := make([]Node, len(res))
	var wg sync.WaitGroup
	for i, r := range res {
		nodes[i] = Node{Node: r.Node, Online: r.Status == "online", Memory: r.Mem, MaxMemory: r.MaxMem}
		if !nodes[i].Online {
			continue
		}
		wg.Go(func() {
			if fault := a.forwardFault(ctx, t, r.Node); fault != "" {
				nodes[i].Online, nodes[i].Fault = false, fault
			}
		})
	}
	wg.Wait()
	return nodes, nil
}

// NodeVersions reads the pve-manager version of each online node, by node. It is a call of its own,
// one request per node, for the checks that need it: Nodes is polled and stays without it. A node
// that is not online, or whose version cannot be read, is missing.
func (a *Accounts) NodeVersions(ctx context.Context, t *Ticket, nodes []Node) map[string]string {
	var mu sync.Mutex
	versions := map[string]string{}
	var wg sync.WaitGroup
	for _, n := range nodes {
		if !n.Online {
			continue
		}
		wg.Go(func() {
			probe, cancel := context.WithTimeout(ctx, cmp.Or(a.probeTimeout, nodeProbeTimeout))
			defer cancel()
			var res struct {
				Version string `json:"version"`
			}
			if err := a.get(probe, t, "/nodes/"+url.PathEscape(n.Node)+"/version", &res); err == nil && res.Version != "" {
				mu.Lock()
				versions[n.Node] = res.Version
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return versions
}

// nodeProbeTimeout bounds the call that tells whether a node answers, so that a node that hangs
// costs the list this long and no more.
const nodeProbeTimeout = 10 * time.Second

// forwardFault asks a node for its status through the node the interface is connected to, and says
// why it did not answer, or "" when it did. Proxmox VE lists a node as online while its member of
// the cluster file system or its certificate is broken, and every call forwarded to it then fails
// with 596. An answer of any kind below 500 shows the call arrived, a refusal for want of a
// privilege included.
func (a *Accounts) forwardFault(ctx context.Context, t *Ticket, node string) string {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(a.probeTimeout, nodeProbeTimeout))
	defer cancel()
	err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/status", &json.RawMessage{})
	var api *APIError
	switch {
	case err == nil, errors.Is(err, ErrForbidden), errors.Is(err, ErrAuthentication):
		return ""
	case errors.As(err, &api) && !strings.HasPrefix(api.Status, "5"):
		return ""
	}
	return Reason(err)
}

// Bridges lists a node's bridges. Proxmox VE shows them to users with Sys.Audit on the node.
func (a *Accounts) Bridges(ctx context.Context, t *Ticket, node string) ([]Bridge, error) {
	var res []struct {
		NetworkIface

		VLANAware int    `json:"bridge_vlan_aware"`
		Comments  string `json:"comments"`
		CIDR      string `json:"cidr"`
		Gateway   string `json:"gateway"`
		CIDR6     string `json:"cidr6"`
		Gateway6  string `json:"gateway6"`
	}
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/network", &res); err != nil {
		return nil, err
	}
	ifaces := make([]NetworkIface, len(res))
	for i := range res {
		ifaces[i] = res[i].NetworkIface
	}
	mtus := BridgeMTUs(ifaces)
	bridges := make([]Bridge, 0, len(mtus))
	for i := range res {
		r := &res[i]
		if _, ok := mtus[r.Iface]; !ok {
			continue
		}
		bridges = append(bridges, Bridge{
			Bridge: r.Iface, Node: node, VLANAware: r.VLANAware != 0, Comment: strings.TrimSpace(r.Comments),
			CIDR: r.CIDR, Gateway: r.Gateway, CIDR6: r.CIDR6, Gateway6: r.Gateway6, MTU: mtus[r.Iface],
		})
	}
	return append(bridges, a.vnets(ctx, t, node)...), nil
}

// vnets lists the VNets a node carries: those of zones that name it or no node. The user sees the
// VNets they hold SDN.Audit on. Where SDN is absent or unreadable the node has its bridges only.
func (a *Accounts) vnets(ctx context.Context, t *Ticket, node string) []Bridge {
	applied, appliedKnown := a.appliedVNets(ctx, t)
	var vnets []struct {
		VNet      string `json:"vnet"`
		Zone      string `json:"zone"`
		Alias     string `json:"alias"`
		VLANAware flag   `json:"vlanaware"`
	}
	if a.get(ctx, t, "/cluster/sdn/vnets", &vnets) != nil {
		return nil
	}
	var zones []struct {
		Zone  string `json:"zone"`
		Type  string `json:"type"`
		Nodes string `json:"nodes"`
		MTU   number `json:"mtu"`
	}
	// Without the zones every VNet is offered, on the strength of its own zone name.
	_ = a.get(ctx, t, "/cluster/sdn/zones", &zones)
	type zoneInfo struct {
		kind  string
		mtu   int
		nodes []string
	}
	known := map[string]zoneInfo{}
	for _, z := range zones {
		info := zoneInfo{kind: z.Type, mtu: int(z.MTU)}
		for n := range strings.SplitSeq(z.Nodes, ",") {
			if n = strings.TrimSpace(n); n != "" {
				info.nodes = append(info.nodes, n)
			}
		}
		known[z.Zone] = info
	}
	var bridges []Bridge
	for _, v := range vnets {
		z := known[v.Zone]
		if appliedKnown && !applied[v.VNet] || v.VNet == "" || v.Zone == "" || len(z.nodes) > 0 && !slices.Contains(z.nodes, node) {
			continue
		}
		bridges = append(bridges, Bridge{
			Bridge: v.VNet, Node: node, VLANAware: bool(v.VLANAware), Zone: v.Zone, ZoneType: z.kind, MTU: ZoneMTU(z.kind, z.mtu),
			Alias: strings.TrimSpace(v.Alias),
		})
	}
	slices.SortFunc(bridges, func(x, y Bridge) int { return strings.Compare(x.Bridge, y.Bridge) })
	return bridges
}

// appliedVNets are the VNets of the running SDN configuration. A VNet saved but not applied is not
// there, and no VM can attach to it. Known is false where the running configuration cannot be read.
func (a *Accounts) appliedVNets(ctx context.Context, t *Ticket) (map[string]bool, bool) {
	var running []struct {
		VNet string `json:"vnet"`
	}
	if a.get(ctx, t, "/cluster/sdn/vnets?running=1", &running) != nil {
		return nil, false
	}
	names := map[string]bool{}
	for _, v := range running {
		names[v.VNet] = true
	}
	return names, true
}

// NodeDNS is how a node resolves names: its DNS servers in order, and its search domain, which is
// empty when the node has none.
type NodeDNS struct {
	Servers []string `json:"servers"`
	Search  string   `json:"search"`
}

// DNS reads a node's resolver settings. Proxmox VE shows them to users with Sys.Audit on the node.
func (a *Accounts) DNS(ctx context.Context, t *Ticket, node string) (NodeDNS, error) {
	var res struct {
		Search string `json:"search"`
		DNS1   string `json:"dns1"`
		DNS2   string `json:"dns2"`
		DNS3   string `json:"dns3"`
	}
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/dns", &res); err != nil {
		return NodeDNS{}, err
	}
	dns := NodeDNS{Servers: []string{}, Search: strings.TrimSpace(res.Search)}
	for _, s := range []string{res.DNS1, res.DNS2, res.DNS3} {
		if s = strings.TrimSpace(s); s != "" {
			dns.Servers = append(dns.Servers, s)
		}
	}
	return dns, nil
}

// NodeTime reads a node's clock. Proxmox VE shows it to users with Sys.Audit on the node.
func (a *Accounts) NodeTime(ctx context.Context, t *Ticket, node string) (time.Time, error) {
	var res struct {
		Time int64 `json:"time"`
	}
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/time", &res); err != nil {
		return time.Time{}, err
	}
	return time.Unix(res.Time, 0), nil
}

// NodeTimeZone reads the IANA time zone a node is set to. Proxmox VE shows it to users with Sys.Audit
// on the node.
func (a *Accounts) NodeTimeZone(ctx context.Context, t *Ticket, node string) (string, error) {
	var res struct {
		TimeZone string `json:"timezone"`
	}
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/time", &res); err != nil {
		return "", err
	}
	return strings.TrimSpace(res.TimeZone), nil
}

// Names are the IDs of the pools, roles, users and groups the user may see. A listing the user may
// not read is nil.
type Names struct {
	Pools, Roles, Users, Groups map[string]bool
}

// AccessNames lists the IDs of the pools, roles, users and groups, for telling whether what a setup
// would create exists already.
func (a *Accounts) AccessNames(ctx context.Context, t *Ticket) (Names, error) {
	var names Names
	for _, l := range [...]struct {
		path, key string
		into      *map[string]bool
	}{
		{"/pools", "poolid", &names.Pools},
		{"/access/roles", "roleid", &names.Roles},
		{"/access/users", "userid", &names.Users},
		{"/access/groups", "groupid", &names.Groups},
	} {
		var res []map[string]any
		err := a.get(ctx, t, l.path, &res)
		if errors.Is(err, ErrForbidden) {
			continue
		}
		if err != nil {
			return Names{}, err
		}
		ids := make(map[string]bool, len(res))
		for _, r := range res {
			if id, ok := r[l.key].(string); ok {
				ids[id] = true
			}
		}
		*l.into = ids
	}
	return names, nil
}

// clusterNode is an entry of /cluster/status.
type clusterNode struct {
	Type string `json:"type"`
	Name string `json:"name"`
	IP   string `json:"ip"`
	// Local is 1 for the node that answers the call.
	Local int `json:"local"`
}

// NodeAddresses lists the addresses Proxmox VE's cluster reports for its nodes, by node. A node on
// its own reports none.
func (a *Accounts) NodeAddresses(ctx context.Context, t *Ticket) (map[string]string, error) {
	var res []clusterNode
	if err := a.get(ctx, t, "/cluster/status", &res); err != nil {
		return nil, err
	}
	addresses := map[string]string{}
	for _, r := range res {
		if r.Type == nodeType && r.IP != "" {
			addresses[r.Name] = r.IP
		}
	}
	return addresses, nil
}

// NextID is the datacenter's range for the free VM ID auto-selection pool (datacenter.cfg, next-id).
// A bound the datacenter does not set is zero. Lower is inclusive and Upper exclusive, as Proxmox
// VE's schema has them ("Lower, inclusive boundary" and "Upper, exclusive boundary").
type NextID struct {
	Lower int `json:"lower"`
	Upper int `json:"upper"`
}

// Proxmox VE's own bounds of the pool when next-id leaves one out.
const (
	DefaultNextIDLower = 100
	DefaultNextIDUpper = 1000000
)

// NextID reads the datacenter's next-id option. Reading /cluster/options needs Sys.Audit on /, and
// a user without it gets ErrForbidden.
func (a *Accounts) NextID(ctx context.Context, t *Ticket) (NextID, error) {
	var res struct {
		// Proxmox VE answers a property string as an object, and the raw text where it cannot
		// parse it.
		NextID json.RawMessage `json:"next-id"`
	}
	if err := a.get(ctx, t, "/cluster/options", &res); err != nil {
		return NextID{}, err
	}
	if len(res.NextID) == 0 {
		return NextID{}, nil
	}
	var object NextID
	if json.Unmarshal(res.NextID, &object) == nil {
		return object, nil
	}
	var text string
	if err := json.Unmarshal(res.NextID, &text); err != nil {
		return NextID{}, fmt.Errorf("proxmox VE GET /cluster/options: next-id: %w", err)
	}
	var out NextID
	for part := range strings.SplitSeq(text, ",") {
		key, value, _ := strings.Cut(part, "=")
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			continue
		}
		switch strings.TrimSpace(key) {
		case "lower":
			out.Lower = n
		case "upper":
			out.Upper = n
		}
	}
	return out, nil
}

// VMIDs lists the IDs of the VMs and containers the user may see, templates included.
func (a *Accounts) VMIDs(ctx context.Context, t *Ticket) ([]int, error) {
	var res []struct {
		VMID int `json:"vmid"`
	}
	if err := a.get(ctx, t, "/cluster/resources?type=vm", &res); err != nil {
		return nil, err
	}
	ids := make([]int, 0, len(res))
	for _, r := range res {
		ids = append(ids, r.VMID)
	}
	return ids, nil
}

// ManagementRuns tells whether a VM sits in the management pool or the backup VM exists, among those
// the user may see.
func (a *Accounts) ManagementRuns(ctx context.Context, t *Ticket) (bool, error) {
	var res []struct {
		Name string `json:"name"`
		Pool string `json:"pool"`
	}
	if err := a.get(ctx, t, "/cluster/resources?type=vm", &res); err != nil {
		return false, err
	}
	for _, r := range res {
		if r.Pool == "kubehenge-management" || r.Name == "kubehenge-backups" {
			return true, nil
		}
	}
	return false, nil
}

// Allowed are those of the nodes given that the rule keeps its resources to: its own, or for a
// negative rule every other one.
func (r *HARule) Allowed(nodes []string) []string {
	var allowed []string
	for _, n := range nodes {
		if slices.Contains(r.Nodes, n) != r.Negative {
			allowed = append(allowed, n)
		}
	}
	return allowed
}

// NodeAffinityPath lists Proxmox VE's HA node-affinity rules, to anyone with Sys.Audit on /.
const NodeAffinityPath = "/cluster/ha/rules?type=node-affinity"

// HARuleEntry is a rule as NodeAffinityPath lists it. Proxmox VE leaves out a flag that is off,
// and writes one that is on as 1.
type HARuleEntry struct {
	Rule     string `json:"rule"`
	Comment  string `json:"comment"`
	Nodes    string `json:"nodes"`
	Affinity string `json:"affinity"`
	Strict   int    `json:"strict"`
	Disable  int    `json:"disable"`
}

// NodeAffinityRules lists the enabled HA node-affinity rules. Proxmox VE shows them to users with
// Sys.Audit on /.
func (a *Accounts) NodeAffinityRules(ctx context.Context, t *Ticket) ([]HARule, error) {
	var res []HARuleEntry
	if err := a.get(ctx, t, NodeAffinityPath, &res); err != nil {
		return nil, err
	}
	return EnabledRules(res), nil
}

// EnabledRules are the rules of a listing that are not disabled.
func EnabledRules(res []HARuleEntry) []HARule {
	rules := make([]HARule, 0, len(res))
	for _, r := range res {
		if r.Disable != 0 {
			continue
		}
		rule := HARule{Rule: r.Rule, Comment: r.Comment, Nodes: []string{}, Negative: r.Affinity == "negative", Strict: r.Strict != 0}
		for entry := range strings.SplitSeq(r.Nodes, ",") {
			// An entry is node or node:priority.
			if node, _, _ := strings.Cut(entry, ":"); node != "" {
				rule.Nodes = append(rule.Nodes, node)
			}
		}
		rules = append(rules, rule)
	}
	return rules
}

// Network looks up the bridge a VM connects to: a VNet's own zone, or LocalZone for a plain bridge,
// as Proxmox VE decides where SDN.Use is checked. A VNet the user may not see reads as a plain
// bridge on releases that answer both alike, and Proxmox VE still checks its zone at the clone.
func (a *Accounts) Network(ctx context.Context, t *Ticket, bridge string) (Network, error) {
	var vnet struct {
		Zone      string `json:"zone"`
		VLANAware flag   `json:"vlanaware"`
	}
	err := a.get(ctx, t, "/cluster/sdn/vnets/"+url.PathEscape(bridge), &vnet)
	if notFound(err) || unknownVNet(err) {
		return Network{Zone: LocalZone}, nil
	}
	if err != nil {
		return Network{}, err
	}
	if vnet.Zone == "" {
		return Network{}, fmt.Errorf("proxmox VE names no zone for VNet %s", bridge)
	}
	n := Network{Zone: vnet.Zone, VLANAware: bool(vnet.VLANAware)}
	if applied, known := a.appliedVNets(ctx, t); known && !applied[bridge] {
		n.Unapplied = true
	}
	var zone struct {
		Type string `json:"type"`
	}
	// Proxmox VE may refuse the zone to a user who may use the VNet. Without its type nothing is
	// known of the tagging, so nothing is refused for it.
	if a.get(ctx, t, "/cluster/sdn/zones/"+url.PathEscape(vnet.Zone), &zone) == nil {
		n.ZoneType = zone.Type
	}
	return n, nil
}

// ErrTwinAppliance is more than one container having the appliance's MAC address, as after a
// restore that kept it, so that the ID found may be another appliance's.
var ErrTwinAppliance = errors.New("several containers have the appliance's MAC address")

// ErrNoAppliance is no container the user sees being the appliance.
var ErrNoAppliance = errors.New("no container visible to this user is the appliance")

// listedGuest is a guest as the cluster's resource list gives it.
type listedGuest struct {
	VMID int    `json:"vmid"`
	Node string `json:"node"`
	Type string `json:"type"`
	Tags string `json:"tags"`
	Pool string `json:"pool"`
}

// ApplianceID finds the appliance's own guest ID: the container tagged kubehenge, or guest hint,
// whose network interface has one of the MAC addresses macs. A restore to another ID or a clone
// leaves the ID the installer recorded behind. A copy restored beside it has the same MAC, so
// hint is tried first. Beside the ID it gives the entries of the container's configuration that
// are text, by their key, such as net0.
func (a *Accounts) ApplianceID(ctx context.Context, t *Ticket, hint int, macs []string) (int, map[string]string, error) {
	var guests []listedGuest
	if err := a.get(ctx, t, "/cluster/resources?type=vm", &guests); err != nil {
		return 0, nil, err
	}
	if i := slices.IndexFunc(guests, func(g listedGuest) bool { return g.VMID == hint }); i > 0 {
		guests[0], guests[i] = guests[i], guests[0]
	}
	var unread error
	found, first := 0, map[string]string(nil)
	for _, g := range guests {
		if g.Type != "lxc" || g.VMID != hint && !slices.Contains(strings.Split(g.Tags, ";"), "kubehenge") {
			continue
		}
		var config map[string]any
		if err := a.get(ctx, t, "/nodes/"+url.PathEscape(g.Node)+"/lxc/"+strconv.Itoa(g.VMID)+"/config", &config); err != nil {
			unread = err
			continue
		}
		if entries := textEntries(config); cardHasMAC(entries, macs) {
			if found != 0 {
				return found, first, ErrTwinAppliance
			}
			found, first = g.VMID, entries
		}
	}
	if found != 0 {
		return found, first, nil
	}
	if unread != nil {
		return 0, nil, unread
	}
	return 0, nil, ErrNoAppliance
}

// textEntries are the entries of a guest's configuration whose values are text.
func textEntries(config map[string]any) map[string]string {
	entries := map[string]string{}
	for key, v := range config {
		if s, ok := v.(string); ok {
			entries[key] = s
		}
	}
	return entries
}

// cardHasMAC tells whether a network card among a container's configuration entries has one of
// the MAC addresses.
func cardHasMAC(entries map[string]string, macs []string) bool {
	for key, s := range entries {
		if strings.HasPrefix(key, "net") && hasMAC(s, macs) {
			return true
		}
	}
	return false
}

// hasMAC tells whether a container's network interface, as its configuration gives it
// ("name=eth0,bridge=vmbr0,hwaddr=BC:24:11:2E:5D:6A,ip=dhcp"), has one of the MAC addresses.
func hasMAC(netConfig string, macs []string) bool {
	for part := range strings.SplitSeq(netConfig, ",") {
		if mac, ok := strings.CutPrefix(part, "hwaddr="); ok {
			return slices.ContainsFunc(macs, func(m string) bool { return strings.EqualFold(m, mac) })
		}
	}
	return false
}

// BackupCovers tells whether an enabled backup job of the Proxmox VE cluster includes the guest,
// by its ID, by all guests, or by its pool. Listing the jobs needs Sys.Audit on /. A guest the user
// does not see is an error: a job of all guests would seem to cover an ID long gone.
func (a *Accounts) BackupCovers(ctx context.Context, t *Ticket, vmid int) (bool, error) {
	node, pool, err := a.guestPlace(ctx, t, vmid)
	if err != nil {
		return false, err
	}
	var jobs []BackupJob
	if err := a.get(ctx, t, "/cluster/backup", &jobs); err != nil {
		return false, err
	}
	return JobsCover(jobs, vmid, node, pool), nil
}

// Templates lists the VM templates in a pool, with their tags. The cluster's resource view reads
// pools and tags afresh, but a VM's name and whether it is a template from the status its node
// broadcast last, which can be seconds old and can still show a removed VM's under a reused VM ID.
// Each VM's configuration says it for certain, before anything is done to the VM by its ID.
//
// A Kubehenge VM on a node that is not online is listed with Down set instead of failing the list,
// since no other node can read its configuration. One whose configuration cannot be read is listed
// with Unread set.
func (a *Accounts) Templates(ctx context.Context, t *Ticket, pool string) ([]Member, error) {
	// A pool's own member list leaves the tags out.
	guests, err := a.VMs(ctx, t)
	if err != nil {
		return nil, err
	}
	var list []Member
	for i := range guests {
		g := &guests[i]
		if g.Pool != pool {
			continue
		}
		m, ok, err := a.templateMember(ctx, t, g)
		if err != nil {
			return nil, err
		}
		if ok {
			list = append(list, m)
		}
	}
	return list, nil
}

// templateMember confirms one VM of the pool from its configuration. It is false for a VM that is
// no template.
func (a *Accounts) templateMember(ctx context.Context, t *Ticket, g *Member) (Member, bool, error) {
	down := func() (Member, bool, error) {
		g.Down = hasTag(g.Tags, "kubehenge")
		return *g, g.Down, nil
	}
	if g.Status == StatusUnknown {
		return down()
	}
	var config struct {
		Name        string `json:"name"`
		Template    int    `json:"template"`
		Description string `json:"description"`
	}
	err := a.get(ctx, t, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(g.Node), g.VMID), &config)
	switch {
	case notFound(err) || err == nil && config.Template != 1:
		return Member{}, false, nil
	case NodeUnreachable(err):
		return down()
	case refused(err):
		// One VM the user may not read does not fail the list.
		g.Unread = hasTag(g.Tags, "kubehenge")
		return *g, g.Unread, nil
	case err != nil:
		return Member{}, false, err
	}
	g.Name, g.Template, g.Notes = config.Name, config.Template, config.Description
	return *g, true, nil
}

// VMs lists every QEMU VM the user may see, of every pool, in one read.
func (a *Accounts) VMs(ctx context.Context, t *Ticket) ([]Member, error) {
	var guests []Member
	if err := a.get(ctx, t, "/cluster/resources?type=vm", &guests); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(guests, func(m Member) bool { return m.Type != "qemu" }), nil
}

// PoolMembers lists a pool's VMs, without their tags.
func (a *Accounts) PoolMembers(ctx context.Context, t *Ticket, pool string) ([]Member, error) {
	var pools []struct {
		Members []Member `json:"members"`
	}
	// /pools/{poolid} cannot name a nested pool such as a cluster's kubehenge/clusters.web.
	err := a.get(ctx, t, "/pools?"+url.Values{"poolid": {pool}}.Encode(), &pools)
	if notFound(err) || err == nil && len(pools) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var vms []Member
	for i := range pools[0].Members {
		if m := &pools[0].Members[i]; m.Type == "qemu" {
			vms = append(vms, *m)
		}
	}
	return vms, nil
}

// VMMACs are the MAC addresses of a VM's network cards, from its configuration.
func (a *Accounts) VMMACs(ctx context.Context, t *Ticket, node string, vmid int) ([]string, error) {
	var config map[string]any
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/qemu/"+strconv.Itoa(vmid)+"/config", &config); err != nil {
		return nil, err
	}
	return cardMACs(textEntries(config)), nil
}

// diskKey matches the entries of a VM's configuration that hold a disk.
var diskKey = regexp.MustCompile(`^((scsi|virtio|sata|ide)\d+|efidisk0|tpmstate0)$`)

// VMDisks are the volumes of a VM's disks, as "storage:volume", from its configuration. CD-ROM
// drives are left out.
func (a *Accounts) VMDisks(ctx context.Context, t *Ticket, node string, vmid int) ([]string, error) {
	var config map[string]any
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/qemu/"+strconv.Itoa(vmid)+"/config", &config); err != nil {
		return nil, err
	}
	var disks []string
	for key, entry := range textEntries(config) {
		volume, _, _ := strings.Cut(entry, ",")
		if diskKey.MatchString(key) && !strings.Contains(entry, "media=cdrom") && volume != "none" {
			disks = append(disks, volume)
		}
	}
	slices.Sort(disks)
	return disks, nil
}

// cardMACs are the MAC addresses in the net entries of a VM's configuration, which read
// "virtio=BC:24:11:2E:5D:6A,bridge=vmbr0".
func cardMACs(entries map[string]string) []string {
	var macs []string
	for key, s := range entries {
		if !strings.HasPrefix(key, "net") {
			continue
		}
		for part := range strings.SplitSeq(s, ",") {
			if _, v, ok := strings.Cut(part, "="); ok {
				if hw, err := net.ParseMAC(v); err == nil {
					macs = append(macs, hw.String())
				}
			}
		}
	}
	return macs
}

// DeleteVM destroys a VM with its disks and waits for Proxmox VE to finish. It searches the storages
// for disks the config does not list. That search fails on one broken storage, so a failed destroy is
// retried once without it.
func (a *Accounts) DeleteVM(ctx context.Context, t *Ticket, node string, vmid int) error {
	err := a.destroyVM(ctx, t, node, vmid, "purge=1&destroy-unreferenced-disks=1")
	var answered *APIError
	if err == nil || ctx.Err() != nil || (errors.As(err, &answered) && strings.HasPrefix(answered.Status, "404")) {
		return err
	}
	if err = a.destroyVM(ctx, t, node, vmid, "purge=1"); err != nil {
		return fmt.Errorf("%w (retried without the search for unreferenced disks, which may leave some of VM %d)", err, vmid)
	}
	return nil
}

func (a *Accounts) destroyVM(ctx context.Context, t *Ticket, node string, vmid int, query string) error {
	path := fmt.Sprintf("/nodes/%s/qemu/%d?%s", url.PathEscape(node), vmid, query)
	req, err := a.newRequest(ctx, http.MethodDelete, path, http.NoBody)
	if err != nil {
		return err
	}
	t.authorise(req)
	var upid string
	if err := a.do(req, &upid); err != nil {
		return err
	}
	return a.waitTask(ctx, t, node, upid)
}

// StopVM stops a VM at once, as pulling its power does, and waits for Proxmox VE to finish. Proxmox
// VE lets VM.PowerMgmt do it, and ends the task without fault for a VM that is already stopped.
func (a *Accounts) StopVM(ctx context.Context, t *Ticket, node string, vmid int) error {
	var upid string
	if err := a.send(ctx, t, http.MethodPost, fmt.Sprintf("/nodes/%s/qemu/%d/status/stop", url.PathEscape(node), vmid), nil, &upid); err != nil {
		return err
	}
	return a.waitTask(ctx, t, node, upid)
}

// RebootVM shuts a VM down and starts it again, as Proxmox VE's Reboot does, without waiting: the
// shutdown waits on the guest. Proxmox VE lets VM.PowerMgmt do it.
func (a *Accounts) RebootVM(ctx context.Context, t *Ticket, node string, vmid int) error {
	return a.send(ctx, t, http.MethodPost, fmt.Sprintf("/nodes/%s/qemu/%d/status/reboot", url.PathEscape(node), vmid), nil, nil)
}

// ReleaseHA removes the HA rules and resources whose comment is prefix and one cluster pool's name,
// the rules first, so that none is left naming a resource that is gone. A pool nested deeper is
// another install's. Proxmox VE lets only Sys.Console on / do it.
func (a *Accounts) ReleaseHA(ctx context.Context, t *Ticket, prefix string) error {
	var rules []struct {
		Rule    string `json:"rule"`
		Comment string `json:"comment"`
	}
	if err := a.get(ctx, t, "/cluster/ha/rules", &rules); err != nil {
		return err
	}
	for _, r := range rules {
		if haOwned(r.Comment, prefix) {
			if err := a.remove(ctx, t, "/cluster/ha/rules/"+url.PathEscape(r.Rule)); err != nil {
				return err
			}
		}
	}
	var resources []struct {
		SID     string `json:"sid"`
		Comment string `json:"comment"`
	}
	if err := a.get(ctx, t, "/cluster/ha/resources", &resources); err != nil {
		return err
	}
	for _, r := range resources {
		if haOwned(r.Comment, prefix) {
			if err := a.remove(ctx, t, "/cluster/ha/resources/"+url.PathEscape(r.SID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// haOwned tells whether comment is prefix and a cluster's pool name. A cluster pool has no "/", so a
// deeper path belongs to a pool nested under this one.
func haOwned(comment, prefix string) bool {
	rest, ok := strings.CutPrefix(comment, prefix)
	return ok && !strings.Contains(rest, "/")
}

// remove sends a DELETE that Proxmox VE answers at once, without a task.
func (a *Accounts) remove(ctx context.Context, t *Ticket, path string) error {
	req, err := a.newRequest(ctx, http.MethodDelete, path, http.NoBody)
	if err != nil {
		return err
	}
	t.authorise(req)
	var ignored any
	return a.do(req, &ignored)
}

// waitTask asks soon at first, as most tasks end within a fraction of a second, and less often the
// longer one runs.
func (a *Accounts) waitTask(ctx context.Context, t *Ticket, node, upid string) error {
	for interval := firstTaskPoll; ; interval = min(interval*taskPollGrowth, lastTaskPoll) {
		var st struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := a.get(ctx, t, fmt.Sprintf("/nodes/%s/tasks/%s/status", url.PathEscape(node), url.PathEscape(upid)), &st); err != nil {
			return err
		}
		if st.Status == "stopped" {
			if st.ExitStatus != "OK" {
				get := func(ctx context.Context, path string, out any) error { return a.get(ctx, t, path, out) }
				return TaskFailed(ctx, get, node, upid, st.ExitStatus)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for proxmox VE task %s: %w", upid, ctx.Err())
		case <-time.After(interval):
		}
	}
}

// refused tells whether Proxmox VE refused a request for want of privileges.
func refused(err error) bool {
	r, ok := errors.AsType[*RefusedError](err)
	return errors.Is(err, ErrForbidden) || ok && r.StatusCode == http.StatusForbidden
}

// notFound tells whether Proxmox VE refused a request because what it names does not exist, which
// it reports only in its status line.
func notFound(err error) bool {
	apiErr, ok := errors.AsType[*APIError](err)
	return ok && strings.Contains(apiErr.Status, "does not exist")
}

// unknownVNet tells whether Proxmox VE refused the vnet parameter as a VNet it knows none of. Newer
// releases answer so for a VNet that does not exist and for one the user may not see alike, where
// older ones said "does not exist" or refused the permission.
func unknownVNet(err error) bool {
	apiErr, ok := errors.AsType[*APIError](err)
	return ok && strings.HasPrefix(apiErr.Errors["vnet"], "could not find vnet")
}
