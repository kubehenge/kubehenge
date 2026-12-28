package provisioner

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// StorageSite is where one Proxmox VE storage can be used.
type StorageSite struct {
	// Shared storages are reachable from every node they are on, the others from the node they belong to.
	Shared bool
	// Nodes are the nodes the storage is configured on, and Active those where it is available.
	Nodes, Active []string
	// NoImages is set where Proxmox VE lists the storage's content and it has no disk images.
	NoImages bool
}

// TemplateSite is where one template's disks are, and how its clones are configured.
type TemplateSite struct {
	Name     string
	VMID     int
	Node     string
	Tags     []string
	Storages []string
	// CPU is the template's own cpu setting, which its clones keep.
	CPU string
	// Hardware is what the template's hardware tags record, zero for one made before they were.
	Hardware templates.Hardware
	Built    time.Time
}

// Sites is where the storages and the templates of a Proxmox VE cluster can be used, as one look
// found them.
type Sites struct {
	Storages  map[string]StorageSite
	Templates []TemplateSite
	// Bridges are the bridges and Open vSwitch bridges of each node whose network could be read.
	Bridges map[string][]string
	// VNets give the zone of each SDN VNet the token sees, and ZoneNodes the nodes each zone is
	// applied on, for the zones the token sees.
	VNets     map[string]string
	ZoneNodes map[string][]string
	// UnappliedVNets are the VNets saved but not in the running SDN configuration. No VM can attach
	// to one. Nil where the running configuration could not be read.
	UnappliedVNets map[string]bool
	// Space is each storage on each node with its free space and how it allocates a disk, read as
	// the interface reads it (pve.StoragesOf).
	Space []pve.Storage
	// Nodes are all the nodes Proxmox VE lists, offline ones too. Nil where they could not be read.
	Nodes []string
	// TaggingVNets are the VNets whose zone puts every frame in a VLAN of its own, so that a VLAN
	// tag on a VM's device would add a second one. A VNet whose zone the token cannot read is not
	// listed.
	TaggingVNets map[string]bool
	// SimpleVNets are the VNets in a simple zone, a separate bridge on each node with no link
	// between them. A VNet whose zone the token cannot read is not listed.
	SimpleVNets map[string]bool
	// pick is the build of a line the cluster being judged is cloned from. Unset, it is the newest.
	pick func(line []string) (time.Time, bool)
}

// SiteSource looks at the storages and templates; *Proxmox is the real one.
type SiteSource interface {
	Sites(ctx context.Context) (*Sites, error)
}

// Sites reads where the storages are available and where the templates' disks are.
func (p *Proxmox) Sites(ctx context.Context) (*Sites, error) {
	var uses []pve.StorageResource
	if err := p.Client.Get(ctx, pve.StorageResourcesPath, &uses); err != nil {
		return nil, fmt.Errorf("listing the storages: %w", err)
	}
	var configs []pve.StorageConfig
	if err := p.Client.Get(ctx, pve.StorageConfigPath, &configs); err != nil {
		// Without the configuration, a storage whose type does not tell counts as thin, which
		// refuses nothing.
		ctrl.LoggerFrom(ctx).V(1).Info("reading the storage configuration", "error", err.Error())
		configs = nil
	}
	s := &Sites{Storages: map[string]StorageSite{}, Space: pve.StoragesOf(uses, configs)}
	for _, u := range uses {
		site := s.Storages[u.Storage]
		site.Shared = site.Shared || u.Shared != 0
		site.Nodes = append(site.Nodes, u.Node)
		// Only a content list that is there and leaves out images counts, as the token may not see it.
		site.NoImages = u.Content != "" && !slices.Contains(strings.Split(u.Content, ","), "images")
		if u.Status == "available" {
			site.Active = append(site.Active, u.Node)
		}
		s.Storages[u.Storage] = site
	}
	inv, err := (&templates.Builder{Client: p.Client, SiteCache: &p.siteCache}).Inventory(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the Proxmox VE templates: %w", err)
	}
	for i, r := range inv.Templates {
		tags := templates.ParseTags(r.Tags)
		at, _ := templates.BuildOf(tags)
		id, _ := templates.VMID(r)
		s.Templates = append(s.Templates, TemplateSite{
			Name: r.Name, VMID: id, Node: r.Node, Tags: tags, Storages: inv.Sites[i].Storages, CPU: inv.Sites[i].CPU, Hardware: inv.Hardware[r.VMID], Built: at,
		})
	}
	p.readNetworks(ctx, s)
	return s, nil
}

// readNetworks reads the bridges of every online node and the SDN zones and VNets. What the token
// cannot read stays unknown, and an unknown is never a reason to leave a node out.
func (p *Proxmox) readNetworks(ctx context.Context, s *Sites) {
	log := ctrl.LoggerFrom(ctx)
	var nodes []pveNode
	if err := p.Client.Get(ctx, "/nodes", &nodes); err != nil {
		log.Error(err, "listing the nodes for their bridges")
		return
	}
	s.Bridges = map[string][]string{}
	s.Nodes = make([]string, len(nodes))
	for i, n := range nodes {
		s.Nodes[i] = n.Node
	}
	for _, n := range nodes {
		if n.Status != nodeOnline {
			continue
		}
		var ifaces []struct {
			Iface string `json:"iface"`
		}
		if err := p.Client.Get(ctx, "/nodes/"+n.Node+"/network?type=any_bridge", &ifaces); err != nil {
			p.sayUnread(log, n.Node, err)
			continue
		}
		p.unanswered.Delete(n.Node)
		bridges := make([]string, len(ifaces))
		for i, iface := range ifaces {
			bridges[i] = iface.Iface
		}
		s.Bridges[n.Node] = bridges
	}
	var vnets []sdnVNet
	if err := p.Client.Get(ctx, "/cluster/sdn/vnets", &vnets); err != nil {
		log.V(1).Info("reading the SDN VNets", "error", err.Error())
		return
	}
	s.VNets = map[string]string{}
	for _, v := range vnets {
		s.VNets[v.VNet] = v.Zone
	}
	inUse := vnets
	var running []sdnVNet
	if err := p.Client.Get(ctx, "/cluster/sdn/vnets?running=1", &running); err == nil {
		inUse = running
		applied := map[string]bool{}
		for _, v := range running {
			applied[v.VNet] = true
		}
		s.UnappliedVNets = map[string]bool{}
		for _, v := range vnets {
			s.UnappliedVNets[v.VNet] = !applied[v.VNet]
		}
	}
	s.TaggingVNets, s.SimpleVNets = p.zoneKinds(ctx, inUse)
	var zones []struct {
		SDN  string `json:"sdn"`
		Node string `json:"node"`
	}
	if err := p.Client.Get(ctx, "/cluster/resources?type=sdn", &zones); err != nil {
		log.V(1).Info("reading where the SDN zones are applied", "error", err.Error())
		return
	}
	s.ZoneNodes = map[string][]string{}
	for _, z := range zones {
		// A zone is listed for each node it is on. One broken VNet marks its whole zone "error".
		s.ZoneNodes[z.SDN] = append(s.ZoneNodes[z.SDN], z.Node)
	}
}

// sayUnread logs a node whose bridges could not be read, once per outage where it does not answer.
func (p *Proxmox) sayUnread(log logr.Logger, node string, err error) {
	if !Passing(err) {
		log.Error(err, "reading a node's bridges", "node", node)
	} else if _, said := p.unanswered.LoadOrStore(node, true); !said {
		log.Info("the node does not answer, so until it does it is not left out for a bridge it lacks", "node", node, "reason", err.Error())
	}
}

// sdnVNet is a VNet as Proxmox VE lists it.
type sdnVNet struct {
	VNet      string  `json:"vnet"`
	Zone      string  `json:"zone"`
	VLANAware pveFlag `json:"vlanaware"`
}

// zoneKinds are the VNets whose zone tags all its traffic, and those in a simple zone. Where the
// zones cannot be read, none is known to be either, so none is listed.
func (p *Proxmox) zoneKinds(ctx context.Context, vnets []sdnVNet) (map[string]bool, map[string]bool) {
	var zones []struct {
		Zone string `json:"zone"`
		Type string `json:"type"`
	}
	if err := p.Client.Get(ctx, "/cluster/sdn/zones", &zones); err != nil {
		ctrl.LoggerFrom(ctx).V(1).Info("reading the SDN zones", "error", err.Error())
		return nil, nil
	}
	types := make(map[string]string, len(zones))
	for _, z := range zones {
		types[z.Zone] = z.Type
	}
	tagging, simple := map[string]bool{}, map[string]bool{}
	for _, v := range vnets {
		if types[v.Zone] == "simple" {
			simple[v.VNet] = true
		}
		if (pve.Network{ZoneType: types[v.Zone], VLANAware: bool(v.VLANAware)}).TagsTraffic() {
			tagging[v.VNet] = true
		}
	}
	return tagging, simple
}

// Hosts are the names of the online nodes that can run the cluster's VMs: whose CPU reaches the
// level its templates run at, where its storage is available and its bridge exists, and from which
// its templates can be cloned.
func (s *Sites) Hosts(c *clusterv1.Cluster, online []Node, fallbackLevel int) []string {
	hosts, _ := hostsWhy(s, c, online, fallbackLevel)
	return hosts
}

// hostsWhy are the Sites' Hosts, and why each online node it leaves out is left out, by node.
func hostsWhy(s *Sites, c *clusterv1.Cluster, online []Node, fallbackLevel int) ([]string, map[string]leftOut) {
	why := map[string]leftOut{}
	need := cpuNeed(s, c, fallbackLevel)
	hosts := nodesFor(online, need)
	for _, n := range online {
		if !slices.Contains(hosts, n.Name) {
			why[n.Name] = cpuLeftOut(need)
		}
	}
	drop := func(reason leftOut, out func(string) bool) {
		hosts = slices.DeleteFunc(hosts, func(n string) bool {
			if out(n) {
				why[n] = reason
				return true
			}
			return false
		})
	}
	if storage, _, err := optionalVariable[string](c, "storage"); err == nil && storage != "" {
		if site, ok := s.Storages[storage]; ok {
			// The volume report names inactive storage from the site itself.
			hosts = slices.DeleteFunc(hosts, func(n string) bool { return !slices.Contains(site.Active, n) })
		}
	}
	if bridge := clusterBridge(c); bridge != "" {
		drop(leftOut{"which has no bridge or VNet " + bridge, "Add " + bridge + " to the node."},
			func(n string) bool { return !s.hasBridge(bridge, n) })
	}
	for _, line := range templateLines(c) {
		if reach, _, constrained := lineReach(s, line); constrained {
			drop(leftOut{"which the cluster's templates cannot be cloned to", "Build the cluster's templates on shared storage."},
				func(n string) bool { return !slices.Contains(reach, n) })
		}
	}
	return hosts, why
}

// CanClone tells whether the cluster's templates can be cloned to the node. It is true where a
// template's disks are not known, which leaves no node out.
func (s *Sites) CanClone(c *clusterv1.Cluster, node string) bool {
	for _, line := range templateLines(c) {
		if reach, _, constrained := lineReach(s, line); constrained && !slices.Contains(reach, node) {
			return false
		}
	}
	return true
}

// Refusal says why the cluster has no node among allowed to run on, for its storage or for its
// templates, or returns nil.
func (s *Sites) Refusal(c *clusterv1.Cluster, allowed []Node) error {
	if len(allowed) == 0 {
		return nil
	}
	names := make([]string, len(allowed))
	for i, n := range allowed {
		names[i] = n.Name
	}
	if err := storageRefusal(s, c, names); err != nil {
		return err
	}
	if err := bridgeRefusal(s, c, names); err != nil {
		return err
	}
	for _, line := range templateLines(c) {
		reach, found, constrained := lineReach(s, line)
		if !constrained || slices.ContainsFunc(names, func(n string) bool { return slices.Contains(reach, n) }) {
			continue
		}
		return templateRefusal(s, &found[0], names)
	}
	return nil
}

// forCluster is the sites as the cluster's machines see its templates: the build that
// NodeImageBuilds.Pick selects for it, as nodeImages patches it in, in place of the newest.
// Where that cannot be told, such as for a Talos cluster, the newest build stands.
func (s *Sites) forCluster(ctx context.Context, r client.Reader, soak time.Duration, c *clusterv1.Cluster) *Sites {
	if s == nil || r == nil || !RefreshesNodes(c) {
		return s
	}
	t, err := NodeImageTime(c)
	if err != nil {
		return s
	}
	builds, err := ClassBuilds(ctx, r, c)
	if err != nil {
		return s
	}
	picked := *s
	picked.pick = func(line []string) (time.Time, bool) { return builds.Pick(line, t, soak) }
	return &picked
}

// templateLines are the template lines a cluster's machines are cloned from. A cluster whose lines
// cannot be worked out is judged by other checks, which report why.
func templateLines(c *clusterv1.Cluster) [][]string {
	if isTalos(c) {
		image, err := TalosImage(c)
		if err != nil {
			return nil
		}
		line, err := TalosLine(image)
		if err != nil {
			return nil
		}
		return [][]string{line}
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return nil
	}
	return lines
}

// newest are the templates of the build of a line that the cluster is cloned from, the newest
// unless the sites were judged for a cluster.
func newest(s *Sites, line []string) []TemplateSite {
	key := templates.LineKey(line)
	var out []TemplateSite
	picked, byPick := time.Time{}, false
	if s.pick != nil {
		picked, byPick = s.pick(line)
	}
	for i := range s.Templates {
		t := &s.Templates[i]
		if templates.LineKey(t.Tags) != key {
			continue
		}
		switch {
		case byPick:
			if t.Built.Equal(picked) {
				out = append(out, *t)
			}
		case len(out) == 0 || t.Built.After(out[0].Built):
			out = append(out[:0], *t)
		case t.Built.Equal(out[0].Built):
			out = append(out, *t)
		}
	}
	return out
}

// reach are the nodes a template can be cloned on: those every one of its storages reaches. A
// storage is reached from every node it is available on when it is shared, otherwise only from the
// template's own node. ok is false for a template with no disk on a storage.
func reach(s *Sites, t *TemplateSite) ([]string, bool) {
	var nodes []string
	for i, name := range t.Storages {
		site, known := s.Storages[name]
		var here []string
		switch {
		case known && site.Shared:
			here = site.Active
		case !known || slices.Contains(site.Active, t.Node):
			here = []string{t.Node}
		}
		if i == 0 {
			nodes = slices.Clone(here)
		} else {
			nodes = slices.DeleteFunc(nodes, func(n string) bool { return !slices.Contains(here, n) })
		}
	}
	return nodes, len(t.Storages) > 0
}

// lineReach are the nodes any template of the newest build of a line can be cloned on.
func lineReach(s *Sites, line []string) ([]string, []TemplateSite, bool) {
	var nodes []string
	found := newest(s, line)
	for i := range found {
		reached, ok := reach(s, &found[i])
		if !ok {
			return nil, found, false
		}
		for _, n := range reached {
			if !slices.Contains(nodes, n) {
				nodes = append(nodes, n)
			}
		}
	}
	return nodes, found, len(found) > 0
}

// cpuNeed is the x86-64 level the cluster's nodes need of its hosts: the one its templates' own cpu
// setting presents when they set one, else fallback, the node OS's.
func cpuNeed(s *Sites, c *clusterv1.Cluster, fallback int) int {
	if cpu, set := templateCPU(s, c); set {
		return cpu.level
	}
	return fallback
}

// templateSetting is a template's cpu setting: the x86-64 level it presents and its model.
type templateSetting struct {
	level int
	model string
}

// templateCPU is the cpu setting of the cluster's newest templates that presents the highest
// x86-64 level. It is false where none of them sets one.
func templateCPU(s *Sites, c *clusterv1.Cluster) (templateSetting, bool) {
	var best templateSetting
	set := false
	for _, line := range templateLines(c) {
		found := newest(s, line)
		for i := range found {
			if level, ok := templates.SettingLevel(found[i].CPU); ok && (!set || level > best.level) {
				best, set = templateSetting{level: level, model: templates.SettingModel(found[i].CPU)}, true
			}
		}
	}
	return best, set
}

// templateNUMA tells whether a newest template of the cluster's lines gives its clones a NUMA
// topology.
func templateNUMA(s *Sites, c *clusterv1.Cluster) bool {
	for _, line := range templateLines(c) {
		if slices.ContainsFunc(newest(s, line), func(t TemplateSite) bool { return t.Hardware.NUMA }) {
			return true
		}
	}
	return false
}

// storageRefusal refuses the cluster's storage, and the storages of its extra StorageClasses, where
// they do not hold disk images or are not available on the nodes it may use.
func storageRefusal(s *Sites, c *clusterv1.Cluster, names []string) error {
	storage, _, err := optionalVariable[string](c, "storage")
	if err != nil {
		return err
	}
	if err = storageRefusalOf(s, storage, names); err != nil {
		return err
	}
	extra, err := storageClassesOf(c)
	if err != nil {
		return err
	}
	for _, class := range extra {
		if err = storageRefusalOf(s, class.Storage, names); err != nil {
			return fmt.Errorf("StorageClass %s: %w", class.Name, err)
		}
	}
	return nil
}

func storageRefusalOf(s *Sites, storage string, names []string) error {
	if storage == "" || len(s.Storages) == 0 {
		return nil
	}
	site, ok := s.Storages[storage]
	switch {
	case !ok:
		return fmt.Errorf("storage %s does not exist or Kubehenge's token cannot see it. Choose another storage", storage)
	case site.NoImages:
		return fmt.Errorf("storage %s does not hold disk images. Choose another storage", storage)
	case slices.ContainsFunc(names, func(n string) bool { return slices.Contains(site.Active, n) }):
		return nil
	case len(site.Active) == 0:
		return fmt.Errorf("storage %s is not available on any node (it is configured on %s). Bring it online or choose another storage",
			storage, strings.Join(site.Nodes, ", "))
	}
	return fmt.Errorf("storage %s is available only on %s, not on the nodes this cluster may use (%s). Choose another storage or allow one of those nodes",
		storage, strings.Join(site.Active, ", "), strings.Join(names, ", "))
}

// clusterBridge is the bridge or VNet the cluster's VMs attach to, or "".
func clusterBridge(c *clusterv1.Cluster) string {
	network, _, err := optionalVariable[nodeNetwork](c, networkVariable)
	if err != nil {
		return ""
	}
	return network.Bridge
}

// hasBridge tells whether a VM attached to the bridge or VNet can run on the node. Only what is
// known counts against a node: one whose network could not be read, a VNet or zone the token does
// not see, and a name found on no node at all (which cannot be told from a VNet the token does not
// see) leave the node in.
func (s *Sites) hasBridge(bridge, node string) bool {
	// The node's own list goes first: Proxmox VE 9 leaves its nodes' zones out of the cluster's
	// resources, so a cluster with older nodes too shows the zone on those alone.
	list, read := s.Bridges[node]
	if slices.Contains(list, bridge) {
		return true
	}
	if s.UnappliedVNets[bridge] {
		return false
	}
	if applied, known := s.ZoneNodes[s.VNets[bridge]]; known {
		return slices.Contains(applied, node)
	}
	if !read {
		return true
	}
	return !slices.ContainsFunc(slices.Collect(maps.Values(s.Bridges)), func(other []string) bool { return slices.Contains(other, bridge) })
}

// bridgeNodes are the nodes the bridge or VNet is known to be on, sorted.
func (s *Sites) bridgeNodes(bridge string) []string {
	nodes := slices.Clone(s.ZoneNodes[s.VNets[bridge]])
	for node, list := range s.Bridges {
		if slices.Contains(list, bridge) {
			nodes = append(nodes, node)
		}
	}
	slices.Sort(nodes)
	return slices.Compact(nodes)
}

func bridgeRefusal(s *Sites, c *clusterv1.Cluster, names []string) error {
	bridge := clusterBridge(c)
	if bridge == "" {
		return nil
	}
	has, known := 0, 0
	on := s.bridgeNodes(bridge)
	for _, n := range names {
		if s.hasBridge(bridge, n) {
			has++
			if slices.Contains(on, n) {
				known++
			}
		}
	}
	// A node that could not be read may well be outside the zone, so it does not count here.
	if known > 1 && s.SimpleVNets[bridge] {
		return fmt.Errorf("VNet %s is in a simple zone, which does not connect nodes. Use a VLAN, VXLAN or EVPN zone, or allow only one node", bridge)
	}
	if has > 0 {
		return nil
	}
	if s.UnappliedVNets[bridge] {
		return fmt.Errorf("VNet %s is saved but not applied. Apply the SDN configuration in Proxmox VE first", bridge)
	}
	kind, fix := "bridge", "Create it on one of them"
	if _, isVNet := s.VNets[bridge]; isVNet {
		kind, fix = "VNet", "Apply its zone to one of them"
	}
	where := "no node"
	if len(on) > 0 {
		where = strings.Join(on, ", ")
	}
	return fmt.Errorf("%s %s is on %s, not on the nodes this cluster may use (%s). %s or allow a node that has it",
		kind, bridge, where, strings.Join(names, ", "), fix)
}

func templateRefusal(s *Sites, t *TemplateSite, names []string) error {
	for _, name := range t.Storages {
		if site, ok := s.Storages[name]; ok && site.Shared {
			continue
		}
		return fmt.Errorf("template %s is on storage %s, which is not shared, so it clones only on node %s. "+
			"Put the templates on shared storage or allow node %s", t.Name, name, t.Node, t.Node)
	}
	return fmt.Errorf("template %s is on storage %s, which is not available on any node this cluster may use (%s). Bring the storage online on one of them or allow another node",
		t.Name, strings.Join(t.Storages, ", "), strings.Join(names, ", "))
}
