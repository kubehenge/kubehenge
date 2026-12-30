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

type StorageSite struct {
	Shared        bool
	Nodes, Active []string
	NoImages      bool
}

type TemplateSite struct {
	Name     string
	VMID     int
	Node     string
	Tags     []string
	Storages []string
	CPU      string
	Hardware templates.Hardware
	Built    time.Time
}

type Sites struct {
	Storages       map[string]StorageSite
	Templates      []TemplateSite
	Bridges        map[string][]string
	VNets          map[string]string
	ZoneNodes      map[string][]string
	UnappliedVNets map[string]bool
	Space          []pve.Storage
	Nodes          []string
	TaggingVNets   map[string]bool
	SimpleVNets    map[string]bool
	pick           func(line []string) (time.Time, bool)
}

type SiteSource interface {
	Sites(ctx context.Context) (*Sites, error)
}

func (p *Proxmox) Sites(ctx context.Context) (*Sites, error) {
	var uses []pve.StorageResource
	if err := p.Client.Get(ctx, pve.StorageResourcesPath, &uses); err != nil {
		return nil, fmt.Errorf("listing the storages: %w", err)
	}
	var configs []pve.StorageConfig
	if err := p.Client.Get(ctx, pve.StorageConfigPath, &configs); err != nil {
		ctrl.LoggerFrom(ctx).V(1).Info("reading the storage configuration", "error", err.Error())
		configs = nil
	}
	s := &Sites{Storages: map[string]StorageSite{}, Space: pve.StoragesOf(uses, configs)}
	for _, u := range uses {
		site := s.Storages[u.Storage]
		site.Shared = site.Shared || u.Shared != 0
		site.Nodes = append(site.Nodes, u.Node)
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
		s.ZoneNodes[z.SDN] = append(s.ZoneNodes[z.SDN], z.Node)
	}
}

func (p *Proxmox) sayUnread(log logr.Logger, node string, err error) {
	if !Passing(err) {
		log.Error(err, "reading a node's bridges", "node", node)
	} else if _, said := p.unanswered.LoadOrStore(node, true); !said {
		log.Info("the node does not answer, so until it does it is not left out for a bridge it lacks", "node", node, "reason", err.Error())
	}
}

type sdnVNet struct {
	VNet      string  `json:"vnet"`
	Zone      string  `json:"zone"`
	VLANAware pveFlag `json:"vlanaware"`
}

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

func (s *Sites) Hosts(c *clusterv1.Cluster, online []Node, fallbackLevel int) []string {
	hosts, _ := hostsWhy(s, c, online, fallbackLevel)
	return hosts
}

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

func (s *Sites) CanClone(c *clusterv1.Cluster, node string) bool {
	for _, line := range templateLines(c) {
		if reach, _, constrained := lineReach(s, line); constrained && !slices.Contains(reach, node) {
			return false
		}
	}
	return true
}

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

func cpuNeed(s *Sites, c *clusterv1.Cluster, fallback int) int {
	if cpu, set := templateCPU(s, c); set {
		return cpu.level
	}
	return fallback
}

type templateSetting struct {
	level int
	model string
}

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

func templateNUMA(s *Sites, c *clusterv1.Cluster) bool {
	for _, line := range templateLines(c) {
		if slices.ContainsFunc(newest(s, line), func(t TemplateSite) bool { return t.Hardware.NUMA }) {
			return true
		}
	}
	return false
}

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

func clusterBridge(c *clusterv1.Cluster) string {
	network, _, err := optionalVariable[nodeNetwork](c, networkVariable)
	if err != nil {
		return ""
	}
	return network.Bridge
}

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
