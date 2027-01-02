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
	firstTaskPoll  = 100 * time.Millisecond
	lastTaskPoll   = 2 * time.Second
	taskPollGrowth = 2
)

type Realm struct {
	Realm   string `json:"realm"`
	Type    string `json:"type"`
	Comment string `json:"comment,omitempty"`
	Default bool   `json:"default,omitempty"`
	TFA     bool   `json:"-"`
}

type Storage struct {
	Storage       string   `json:"storage"`
	Node          string   `json:"node"`
	Shared        bool     `json:"shared"`
	Content       []string `json:"content"`
	Active        bool     `json:"active"`
	Type          string   `json:"type,omitempty"`
	Backing       string   `json:"backing,omitempty"`
	Sparse        *bool    `json:"sparse,omitempty"`
	Preallocation string   `json:"preallocation,omitempty"`
	Avail         int64    `json:"avail"`
	Total         int64    `json:"total"`
}

type Node struct {
	Node      string `json:"node"`
	Online    bool   `json:"online"`
	Fault     string `json:"fault,omitempty"`
	Memory    int64  `json:"memory,omitempty"`
	MaxMemory int64  `json:"maxMemory,omitempty"`
}

func (n *Node) Offline() bool { return !n.Online && n.Fault == "" }

type Bridge struct {
	Bridge    string `json:"bridge"`
	Node      string `json:"node"`
	VLANAware bool   `json:"vlanAware"`
	Comment   string `json:"comment,omitempty"`
	CIDR      string `json:"cidr,omitempty"`
	Gateway   string `json:"gateway,omitempty"`
	CIDR6     string `json:"cidr6,omitempty"`
	Gateway6  string `json:"gateway6,omitempty"`
	MTU       int    `json:"mtu,omitempty"`
	Zone      string `json:"zone,omitempty"`
	ZoneType  string `json:"zoneType,omitempty"`
	Alias     string `json:"alias,omitempty"`
}

const LocalZone = "localnetwork"

func (b *Bridge) Ref() string {
	if b.Zone == "" {
		return b.Bridge
	}
	return b.Zone + "/" + b.Bridge
}

func (b *Bridge) InZone() string {
	if b.Zone == "" {
		return LocalZone
	}
	return b.Zone
}

func SplitBridge(ref string) (string, string) {
	if zone, name, ok := strings.Cut(ref, "/"); ok {
		return zone, name
	}
	return LocalZone, ref
}

type Network struct {
	Zone      string
	ZoneType  string
	VLANAware bool
	Unapplied bool
}

func (n Network) TagsTraffic() bool {
	return (n.ZoneType == "vlan" || n.ZoneType == "qinq") && !n.VLANAware
}

func VLANOnTaggedNetwork(vnet string) string {
	return "VNet " + vnet + " is in a VLAN zone and tags already. Leave the VLAN tag empty."
}

type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = s == "1" || s == "true"
	return nil
}

const defaultBridgeMTU = 1500

const vxlanZoneMTU = 1450

func ZoneMTU(kind string, mtu int) int {
	if mtu == 0 && (kind == "vxlan" || kind == "evpn") {
		return vxlanZoneMTU
	}
	return mtu
}

type NetworkIface struct {
	Iface       string `json:"iface"`
	Type        string `json:"type"`
	BridgePorts string `json:"bridge_ports"`
	MTU         number `json:"mtu"`
}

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

type number int

func (n *number) UnmarshalJSON(raw []byte) error {
	v, err := strconv.Atoi(strings.Trim(string(raw), `"`))
	if err != nil {
		return fmt.Errorf("reading %s as a number: %w", raw, err)
	}
	*n = number(v)
	return nil
}

type HARule struct {
	Rule     string   `json:"rule"`
	Comment  string   `json:"comment,omitempty"`
	Nodes    []string `json:"nodes"`
	Negative bool     `json:"negative,omitempty"`
	Strict   bool     `json:"strict,omitempty"`
}

type Member struct {
	VMID     int     `json:"vmid"`
	Node     string  `json:"node"`
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Template int     `json:"template"`
	Tags     string  `json:"tags"`
	Status   string  `json:"status"`
	CPU      float64 `json:"cpu"`
	Cores    float64 `json:"maxcpu"`
	Memory   int64   `json:"mem"`
	MaxMem   int64   `json:"maxmem"`
	Uptime   int64   `json:"uptime"`
	MaxDisk  int64   `json:"maxdisk"`
	Pool     string  `json:"pool"`
	Down     bool    `json:"-"`
	Unread   bool    `json:"-"`
	Notes    string  `json:"-"`
}

const StatusUnknown = "unknown"

func NodeUnreachable(err error) bool {
	apiErr, ok := errors.AsType[*APIError](err)
	return ok && (strings.HasPrefix(apiErr.Status, "595") || strings.HasPrefix(apiErr.Status, "596"))
}

func StaleDigest(err error) bool {
	return err != nil && strings.Contains(err.Error(), "by other user")
}

func hasTag(tags, tag string) bool {
	return slices.Contains(strings.Split(tags, ";"), tag)
}

type LoadPoint struct {
	Time int64    `json:"time"`
	CPU  *float64 `json:"cpu"`
}

func (a *Accounts) VMLoad(ctx context.Context, t *Ticket, node string, vmid int) ([]LoadPoint, error) {
	var points []LoadPoint
	path := fmt.Sprintf("/nodes/%s/qemu/%d/rrddata?timeframe=hour&cf=AVERAGE", url.PathEscape(node), vmid)
	if err := a.get(ctx, t, path, &points); err != nil {
		return nil, err
	}
	return points, nil
}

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
		TFA     string `json:"tfa"`
	}
	if err := a.do(req, &res); err != nil {
		return nil, err
	}
	realms := make([]Realm, 0, len(res))
	for _, r := range res {
		realms = append(realms, Realm{Realm: r.Realm, Type: r.Type, Comment: r.Comment, Default: r.Default != 0, TFA: r.TFA != ""})
	}
	slices.SortFunc(realms, func(x, y Realm) int { return strings.Compare(x.Realm, y.Realm) })
	return realms, nil
}

const (
	storageLVM     = "lvm"
	storageLVMThin = "lvmthin"
	storageZFSPool = "zfspool"
)

func isZFS(plugin string) bool { return plugin == storageZFSPool || plugin == "zfs" }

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

const StorageResourcesPath = "/cluster/resources?type=storage"

const StorageConfigPath = "/storage"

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

type StorageConfig struct {
	Storage       string `json:"storage"`
	VGName        string `json:"vgname"`
	Pool          string `json:"pool"`
	Sparse        any    `json:"sparse"`
	Preallocation string `json:"preallocation"`
}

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

func (a *Accounts) Storages(ctx context.Context, t *Ticket) ([]Storage, error) {
	var res []StorageResource
	if err := a.get(ctx, t, StorageResourcesPath, &res); err != nil {
		return nil, err
	}
	var configs []StorageConfig
	if err := a.get(ctx, t, StorageConfigPath, &configs); err != nil {
		configs = nil
	}
	return StoragesOf(res, configs), nil
}

const ClusterMembersPath = "/cluster/config/nodes"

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

const nodeProbeTimeout = 10 * time.Second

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

type NodeDNS struct {
	Servers []string `json:"servers"`
	Search  string   `json:"search"`
}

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

func (a *Accounts) NodeTime(ctx context.Context, t *Ticket, node string) (time.Time, error) {
	var res struct {
		Time int64 `json:"time"`
	}
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/time", &res); err != nil {
		return time.Time{}, err
	}
	return time.Unix(res.Time, 0), nil
}

func (a *Accounts) NodeTimeZone(ctx context.Context, t *Ticket, node string) (string, error) {
	var res struct {
		TimeZone string `json:"timezone"`
	}
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/time", &res); err != nil {
		return "", err
	}
	return strings.TrimSpace(res.TimeZone), nil
}

type Names struct {
	Pools, Roles, Users, Groups map[string]bool
}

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

type ClusterStatus struct {
	Name    string
	Quorate bool
}

// Status names the Proxmox VE cluster, or its one node, and says whether it has quorum.
func (a *Accounts) Status(ctx context.Context, t *Ticket) (ClusterStatus, error) {
	var res []struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Quorate int    `json:"quorate"`
	}
	if err := a.get(ctx, t, "/cluster/status", &res); err != nil {
		return ClusterStatus{}, err
	}
	// A node on its own has no cluster entry and so no quorum to lose.
	out := ClusterStatus{Quorate: true}
	for _, r := range res {
		switch r.Type {
		case "cluster":
			return ClusterStatus{Name: r.Name, Quorate: r.Quorate == 1}, nil
		case "node":
			out.Name = r.Name
		}
	}
	return out, nil
}

type clusterNode struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	IP    string `json:"ip"`
	Local int    `json:"local"`
}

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

type NextID struct {
	Lower int `json:"lower"`
	Upper int `json:"upper"`
}

const (
	DefaultNextIDLower = 100
	DefaultNextIDUpper = 1000000
)

func (a *Accounts) NextID(ctx context.Context, t *Ticket) (NextID, error) {
	var res struct {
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

func (r *HARule) Allowed(nodes []string) []string {
	var allowed []string
	for _, n := range nodes {
		if slices.Contains(r.Nodes, n) != r.Negative {
			allowed = append(allowed, n)
		}
	}
	return allowed
}

const NodeAffinityPath = "/cluster/ha/rules?type=node-affinity"

type HARuleEntry struct {
	Rule     string `json:"rule"`
	Comment  string `json:"comment"`
	Nodes    string `json:"nodes"`
	Affinity string `json:"affinity"`
	Strict   int    `json:"strict"`
	Disable  int    `json:"disable"`
}

func (a *Accounts) NodeAffinityRules(ctx context.Context, t *Ticket) ([]HARule, error) {
	var res []HARuleEntry
	if err := a.get(ctx, t, NodeAffinityPath, &res); err != nil {
		return nil, err
	}
	return EnabledRules(res), nil
}

func EnabledRules(res []HARuleEntry) []HARule {
	rules := make([]HARule, 0, len(res))
	for _, r := range res {
		if r.Disable != 0 {
			continue
		}
		rule := HARule{Rule: r.Rule, Comment: r.Comment, Nodes: []string{}, Negative: r.Affinity == "negative", Strict: r.Strict != 0}
		for entry := range strings.SplitSeq(r.Nodes, ",") {
			if node, _, _ := strings.Cut(entry, ":"); node != "" {
				rule.Nodes = append(rule.Nodes, node)
			}
		}
		rules = append(rules, rule)
	}
	return rules
}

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
	if a.get(ctx, t, "/cluster/sdn/zones/"+url.PathEscape(vnet.Zone), &zone) == nil {
		n.ZoneType = zone.Type
	}
	return n, nil
}

var ErrTwinAppliance = errors.New("several containers have the appliance's MAC address")

var ErrNoAppliance = errors.New("no container visible to this user is the appliance")

type listedGuest struct {
	VMID int    `json:"vmid"`
	Node string `json:"node"`
	Type string `json:"type"`
	Tags string `json:"tags"`
	Pool string `json:"pool"`
}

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

func textEntries(config map[string]any) map[string]string {
	entries := map[string]string{}
	for key, v := range config {
		if s, ok := v.(string); ok {
			entries[key] = s
		}
	}
	return entries
}

func cardHasMAC(entries map[string]string, macs []string) bool {
	for key, s := range entries {
		if strings.HasPrefix(key, "net") && hasMAC(s, macs) {
			return true
		}
	}
	return false
}

func hasMAC(netConfig string, macs []string) bool {
	for part := range strings.SplitSeq(netConfig, ",") {
		if mac, ok := strings.CutPrefix(part, "hwaddr="); ok {
			return slices.ContainsFunc(macs, func(m string) bool { return strings.EqualFold(m, mac) })
		}
	}
	return false
}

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

func (a *Accounts) Templates(ctx context.Context, t *Ticket, pool string) ([]Member, error) {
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
		g.Unread = hasTag(g.Tags, "kubehenge")
		return *g, g.Unread, nil
	case err != nil:
		return Member{}, false, err
	}
	g.Name, g.Template, g.Notes = config.Name, config.Template, config.Description
	return *g, true, nil
}

func (a *Accounts) VMs(ctx context.Context, t *Ticket) ([]Member, error) {
	var guests []Member
	if err := a.get(ctx, t, "/cluster/resources?type=vm", &guests); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(guests, func(m Member) bool { return m.Type != "qemu" }), nil
}

func (a *Accounts) PoolMembers(ctx context.Context, t *Ticket, pool string) ([]Member, error) {
	var pools []struct {
		Members []Member `json:"members"`
	}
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

func (a *Accounts) VMMACs(ctx context.Context, t *Ticket, node string, vmid int) ([]string, error) {
	var config map[string]any
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/qemu/"+strconv.Itoa(vmid)+"/config", &config); err != nil {
		return nil, err
	}
	return cardMACs(textEntries(config)), nil
}

var diskKey = regexp.MustCompile(`^((scsi|virtio|sata|ide)\d+|efidisk0|tpmstate0)$`)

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

func (a *Accounts) StopVM(ctx context.Context, t *Ticket, node string, vmid int) error {
	var upid string
	if err := a.send(ctx, t, http.MethodPost, fmt.Sprintf("/nodes/%s/qemu/%d/status/stop", url.PathEscape(node), vmid), nil, &upid); err != nil {
		return err
	}
	return a.waitTask(ctx, t, node, upid)
}

func (a *Accounts) RebootVM(ctx context.Context, t *Ticket, node string, vmid int) error {
	return a.send(ctx, t, http.MethodPost, fmt.Sprintf("/nodes/%s/qemu/%d/status/reboot", url.PathEscape(node), vmid), nil, nil)
}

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

func haOwned(comment, prefix string) bool {
	rest, ok := strings.CutPrefix(comment, prefix)
	return ok && !strings.Contains(rest, "/")
}

func (a *Accounts) remove(ctx context.Context, t *Ticket, path string) error {
	req, err := a.newRequest(ctx, http.MethodDelete, path, http.NoBody)
	if err != nil {
		return err
	}
	t.authorise(req)
	var ignored any
	return a.do(req, &ignored)
}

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

func refused(err error) bool {
	r, ok := errors.AsType[*RefusedError](err)
	return errors.Is(err, ErrForbidden) || ok && r.StatusCode == http.StatusForbidden
}

func notFound(err error) bool {
	apiErr, ok := errors.AsType[*APIError](err)
	return ok && strings.Contains(apiErr.Status, "does not exist")
}

func unknownVNet(err error) bool {
	apiErr, ok := errors.AsType[*APIError](err)
	return ok && strings.HasPrefix(apiErr.Errors["vnet"], "could not find vnet")
}
