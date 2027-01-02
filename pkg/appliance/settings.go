package appliance

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const MinPassphrase = 16

type Settings struct {
	held               map[string]string
	Nodes              []string               `json:"nodes"`
	ImageDatastore     string                 `json:"imageDatastore"`
	VMDatastore        string                 `json:"vmDatastore"`
	Bridge             string                 `json:"bridge"`
	VLAN               *int                   `json:"vlan,omitempty"`
	MTU                int                    `json:"mtu,omitempty"`
	IPFamilies         []string               `json:"ipFamilies,omitempty"`
	NodeAddresses      []string               `json:"nodeAddresses"`
	NodeAddressesIPv6  []string               `json:"nodeAddressesIPv6,omitempty"`
	APIAddress         string                 `json:"apiAddress"`
	Gateway            string                 `json:"gateway"`
	GatewayIPv6        string                 `json:"gatewayIPv6,omitempty"`
	DNSServers         []string               `json:"dnsServers"`
	SearchDomains      []string               `json:"searchDomains,omitempty"`
	TimeServers        []string               `json:"timeServers,omitempty"`
	WorkloadDatastores []string               `json:"workloadDatastores"`
	WorkloadBridges    []string               `json:"workloadBridges"`
	BootstrapDatastore string                 `json:"bootstrapDatastore"`
	RegistryMirrors    map[string][]string    `json:"registryMirrors,omitempty"`
	ChartRepositories  *ChartRepositories     `json:"chartRepositories,omitempty"`
	ReleaseMirror      *ReleaseMirror         `json:"releaseMirror,omitempty"`
	SiteCA             string                 `json:"siteCA,omitempty"`
	SiteBundle         string                 `json:"siteBundle,omitempty"`
	TimeZone           string                 `json:"timeZone,omitempty"`
	WorkloadVMIDRange  *provisioner.VMIDRange `json:"workloadVMIDRange,omitempty"`
	ControllerImage    string                 `json:"controllerImage,omitempty"`
	// The release ControllerImage was set under. A later release runs its own controller.
	ControllerImageRelease string         `json:"controllerImageRelease,omitempty"`
	PodSubnets             []string       `json:"podSubnets,omitempty"`
	ServiceSubnets         []string       `json:"serviceSubnets,omitempty"`
	ClusterOIDC            []OIDCProvider `json:"clusterOIDC,omitempty"`
	BackupTargets          []BackupTarget `json:"backupTargets,omitempty"`
	ProxmoxHA              bool           `json:"proxmoxHA,omitempty"`
	EtcdRestore            *bool          `json:"etcdRestore,omitempty"`
	restoreLeftOff         bool
	HeadlampSignIn         *bool            `json:"headlampSignIn,omitempty"`
	HeadlampActions        *bool            `json:"headlampActions,omitempty"`
	OfferHARules           bool             `json:"offerHARules,omitempty"`
	TemplateRefresh        *TemplateRefresh `json:"templateRefresh,omitempty"`
	ClusterSysAudit        *bool            `json:"clusterSysAudit,omitempty"`
	NodeBootLogs           *bool            `json:"nodeBootLogs,omitempty"`
	ExtraClusterNamespaces []string         `json:"extraClusterNamespaces,omitempty"`
	APIAuditLog            *bool            `json:"apiAuditLog,omitempty"`
	Proxy                  *Proxy           `json:"proxy,omitempty"`
}

func (s *Settings) KeepsProxySecret(saved *Settings) {
	if saved != nil {
		s.Proxy.KeepsSecret(saved.Proxy)
	}
}

func (s *Settings) KeepsSwitches(saved *Settings) {
	if saved != nil {
		s.EtcdRestore = cmp.Or(s.EtcdRestore, saved.EtcdRestore)
		s.HeadlampSignIn = cmp.Or(s.HeadlampSignIn, saved.HeadlampSignIn)
		s.HeadlampActions = cmp.Or(s.HeadlampActions, saved.HeadlampActions)
	}
}

func (s *Settings) Redacted() *Settings {
	if s == nil {
		return nil
	}
	out := *s
	out.Proxy = s.Proxy.Redacted()
	return &out
}

type TemplateRefresh struct {
	Enabled        bool   `json:"enabled"`
	Weekday        string `json:"weekday,omitempty"`
	Time           string `json:"time,omitempty"`
	TimeZone       string `json:"timeZone,omitempty"`
	Storage        string `json:"storage,omitempty"`
	Node           string `json:"node,omitempty"`
	CreatorBuilds  bool   `json:"creatorBuilds,omitempty"`
	KubeadmPatches *bool  `json:"kubeadmPatches,omitempty"`
}

var RefreshWeekdays = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

func (s *Settings) GivesClusterSysAudit() bool {
	return s.ClusterSysAudit == nil || *s.ClusterSysAudit
}

func (s *Settings) RestoresEtcd() bool {
	return !s.restoreLeftOff && (s.EtcdRestore == nil || *s.EtcdRestore)
}

func (s *Settings) LeaveEtcdRestoreOff() { s.restoreLeftOff = s.EtcdRestore == nil }

func (s *Settings) EtcdRestoreLeftOff() bool { return s.restoreLeftOff }

func (s *Settings) SignsInToHeadlamp() bool {
	return s.HeadlampSignIn == nil || *s.HeadlampSignIn
}

func (s *Settings) OffersHeadlampActions() bool {
	return s.HeadlampActions == nil || *s.HeadlampActions
}

func (s *Settings) ReadsNodeBootLogs() bool {
	return s.NodeBootLogs == nil || *s.NodeBootLogs
}

func (s *Settings) LogsAPIAudit() bool {
	return s.APIAuditLog == nil || *s.APIAuditLog
}

func (s *Settings) RefreshesTemplates() bool {
	return s.TemplateRefresh == nil || s.TemplateRefresh.Enabled
}

func (r *TemplateRefresh) check(p *problems, workloadDatastores []string) {
	if !r.Enabled {
		return
	}
	if r.Weekday != "" && !slices.Contains(RefreshWeekdays, r.Weekday) {
		p.addf("Template refresh day: one of %s", strings.Join(RefreshWeekdays, ", "))
	}
	if r.Time != "" {
		if _, err := time.Parse("15:04", r.Time); err != nil || len(r.Time) != len("15:04") {
			p.addf("Template refresh time: HH:MM")
		}
	}
	if r.TimeZone != "" {
		if _, err := time.LoadLocation(r.TimeZone); err != nil || r.TimeZone == "Local" {
			p.addf("Template refresh time zone: an IANA time zone, such as Europe/Berlin")
		}
	}
	if r.Storage != "" && !slices.Contains(workloadDatastores, r.Storage) {
		p.addf("Template disks: one of the cluster storages")
	}
	if r.Node != "" && !provisioner.ValidHostName(r.Node) {
		p.addf("Template build node: a Proxmox VE node name")
	}
}

func moduleTemplateRefresh(r *TemplateRefresh, siteZone string) map[string]any {
	out := map[string]any{}
	if r == nil {
		return out
	}
	out["enabled"] = r.Enabled
	out["creator_builds"] = r.CreatorBuilds
	if siteZone != "" {
		out["time_zone"] = siteZone
	}
	if r.KubeadmPatches != nil {
		out["kubeadm_patches"] = *r.KubeadmPatches
	}
	for key, value := range map[string]string{
		"weekday": r.Weekday, "time": r.Time, "time_zone": r.TimeZone, "storage": r.Storage,
		"node": r.Node,
	} {
		if value != "" {
			out[key] = value
		}
	}
	return out
}

type OIDCProvider = provisioner.OIDCProvider

const (
	minVLAN = 1
	maxVLAN = 4094
)

const (
	minMTU = 1280
	maxMTU = 65520
)

var bridgeRef = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*/)?[A-Za-z0-9][A-Za-z0-9._-]*$`)

func ValidPassphrase(p string) error {
	if len([]rune(p)) < MinPassphrase {
		return fmt.Errorf("the passphrase needs at least %d characters", MinPassphrase)
	}
	for _, r := range p {
		if !unicode.IsPrint(r) {
			return errors.New("the passphrase may hold only printable characters")
		}
	}
	return nil
}

type problems []string

func (p *problems) addf(format string, a ...any) { *p = append(*p, fmt.Sprintf(format, a...)) }

func (p *problems) err() error {
	if len(*p) == 0 {
		return nil
	}
	return errors.New(strings.Join(*p, "; "))
}

type subnets struct {
	pods, services []string
}

const (
	familyIPv4 = "IPv4"
	familyIPv6 = "IPv6"
)

var (
	podCandidates = map[string][]string{
		familyIPv4: {"10.244.0.0/16", "172.21.0.0/16", "10.201.0.0/16"},
		familyIPv6: {"fd5e:4b1c:9a20::/56", "fd5e:4b1c:9a30::/56", "fd5e:4b1c:9a40::/56"},
	}
	serviceCandidates = map[string][]string{
		familyIPv4: {"10.96.0.0/12", "172.20.0.0/16", "10.200.0.0/16"},
		familyIPv6: {"fd5e:4b1c:9a21::/112", "fd5e:4b1c:9a31::/112", "fd5e:4b1c:9a41::/112"},
	}
)

const maxFamilies = 2

const (
	minIPv6PodBits, maxIPv6PodBits         = 48, 63
	minIPv6ServiceBits, maxIPv6ServiceBits = 108, 120
)

func (s *Settings) Families() []string {
	if len(s.IPFamilies) == 0 {
		return []string{familyIPv4}
	}
	return s.IPFamilies
}

func (s *Settings) HasIPv6() bool { return slices.Contains(s.Families(), familyIPv6) }

var nodeCounts = []int{1, 3, 5}

func (s *Settings) NodeCount() int { return len(s.addressesOf(s.Families()[0])) }

func inFamily(a netip.Addr, family string) bool {
	if a.Zone() != "" {
		return false
	}
	if family == familyIPv6 {
		return a.Is6() && !a.Is4In6()
	}
	return a.Is4()
}

func gatewayReaches(address netip.Prefix, gateway netip.Addr) bool {
	return address.Contains(gateway) || (address.Addr().Is6() && gateway.Is6() && gateway.IsLinkLocalUnicast())
}

type familyNet struct {
	family  string
	gateway netip.Addr
	network netip.Prefix
	nodes   map[netip.Addr]bool
}

func (s *Settings) Validate() error {
	return validateSettings(s, time.Now(), nil)
}

func (s *Settings) ValidateAgainst(saved *Settings) error {
	if saved == nil {
		return s.Validate()
	}
	siteCANow := time.Now()
	if saved.SiteCA != "" && strings.TrimSpace(saved.SiteCA) == strings.TrimSpace(s.SiteCA) {
		siteCANow = time.Time{}
	}
	return validateSettings(s, siteCANow, saved.BackupTargets)
}

func validateSettings(s *Settings, siteCANow time.Time, savedTargets []BackupTarget) error {
	var p problems
	families := s.checkFamilies(&p)
	s.checkNodes(&p)
	s.checkPlacement(&p)
	nets := make([]familyNet, 0, len(families))
	for _, family := range families {
		nets = append(nets, s.checkFamilyAddresses(&p, family))
	}
	if len(nets) > 0 {
		s.checkAPIAddress(&p, &nets[0])
	}
	if len(nets) == maxFamilies && len(s.NodeAddresses) != len(s.NodeAddressesIPv6) {
		label, _ := familyLabels(families[1], len(families))
		p.addf("%s: as many as the %s ones, in the same node order", label, families[0])
	}
	s.checkServers(&p, families)
	s.checkSubnets(&p, families)
	s.checkMirrors(&p)
	s.ChartRepositories.check(&p)
	s.ReleaseMirror.check(&p, time.Now())
	s.checkSiteDefaults(&p, siteCANow)
	if err := provisioner.ValidOIDC(s.ClusterOIDC); err != nil {
		p.addf("Identity providers: %s", err)
	}
	if err := ValidBackupTargets(s.BackupTargets, savedTargets...); err != nil {
		p.addf("Backup targets: %s", err)
	}
	if s.TemplateRefresh != nil {
		s.TemplateRefresh.check(&p, s.WorkloadDatastores)
	}
	s.checkNamespaces(&p)
	checkProxySetting(s.Proxy, &p)
	if err := p.err(); err != nil {
		return err
	}
	_, err := s.ranges()
	return err
}

func (s *Settings) KeepsFixed(was *Settings, placed []string) error {
	var p problems
	if !slices.Equal(s.Families(), was.Families()) {
		p.addf("Address families: stay %s once the management cluster exists", strings.Join(was.Families(), ", "))
	}
	shown := len(was.Families())
	for _, f := range [...]string{familyIPv4, familyIPv6} {
		label, gateway := familyLabels(f, shown)
		if changesAddresses(s.addressesOf(f), was.addressesOf(f)) {
			p.addf("%s: the nodes there keep theirs (%s), and more can only be added after them", label, strings.Join(was.addressesOf(f), ", "))
		}
		if s.gatewayOf(f) != was.gatewayOf(f) {
			p.addf("%s: stays %s once the management cluster exists", gateway, was.gatewayOf(f))
		}
	}
	if !slices.Equal(s.Nodes, was.Nodes) {
		s.keepsPlaced(placed, &p)
	}
	for _, f := range [...]struct{ label, now, then string }{
		{"API address", s.APIAddress, was.APIAddress},
		{"VM disks", s.VMDatastore, was.VMDatastore},
	} {
		if f.now != f.then {
			p.addf("%s: stays %s once the management cluster exists", f.label, f.then)
		}
	}
	now, err := s.ranges()
	then, thenErr := was.ranges()
	if err == nil && thenErr == nil {
		if !slices.Equal(now.pods, then.pods) {
			p.addf("Pod ranges: stay %s once the management cluster exists", strings.Join(then.pods, ", "))
		}
		if !slices.Equal(now.services, then.services) {
			p.addf("Service ranges: stay %s once the management cluster exists", strings.Join(then.services, ", "))
		}
	}
	return p.err()
}

func (s *Settings) addressesOf(family string) []string {
	if family == familyIPv6 {
		return s.NodeAddressesIPv6
	}
	return s.NodeAddresses
}

func (s *Settings) gatewayOf(family string) string {
	if family == familyIPv6 {
		return s.GatewayIPv6
	}
	return s.Gateway
}

func (s *Settings) checkNodes(p *problems) {
	if len(s.Nodes) == 0 || len(s.Nodes) > s.NodeCount() {
		p.addf("Proxmox VE nodes: at least one, and no more than there are node addresses")
	}
	if slices.ContainsFunc(s.Nodes, func(n string) bool { return strings.TrimSpace(n) == "" }) {
		p.addf("Proxmox VE nodes: name every node")
	}
}

func (s *Settings) checkPlacement(p *problems) {
	for _, f := range [...]struct{ label, value string }{
		{"VM disks", s.VMDatastore}, {"Talos image", s.ImageDatastore}, {"Cloud-init images", s.BootstrapDatastore},
	} {
		if strings.TrimSpace(f.value) == "" {
			p.addf("%s: choose a storage", f.label)
		}
	}
	if !bridgeRef.MatchString(s.Bridge) {
		p.addf("Bridge: choose one")
	}
	if s.VLAN != nil && (*s.VLAN < minVLAN || *s.VLAN > maxVLAN) {
		p.addf("VLAN tag: %d to %d", minVLAN, maxVLAN)
	}
	if s.MTU != 0 && (s.MTU < minMTU || s.MTU > maxMTU) {
		p.addf("MTU: %d to %d", minMTU, maxMTU)
	}
}

func (s *Settings) checkFamilies(p *problems) []string {
	families := s.Families()
	valid := len(families) <= maxFamilies && len(slices.Compact(slices.Sorted(slices.Values(families)))) == len(families) &&
		!slices.ContainsFunc(families, func(f string) bool { return f != familyIPv4 && f != familyIPv6 })
	if !valid {
		p.addf("Address families: IPv4, IPv6, or both with the primary one first")
		return nil
	}
	for _, f := range [...]string{familyIPv4, familyIPv6} {
		if slices.Contains(families, f) {
			continue
		}
		label, gateway := familyLabels(f, maxFamilies)
		if len(s.addressesOf(f)) > 0 {
			p.addf("%s: leave empty, the cluster has no %s", label, f)
		}
		if s.gatewayOf(f) != "" {
			p.addf("%s: leave empty, the cluster has no %s", gateway, f)
		}
	}
	return families
}

func familyLabels(family string, shown int) (string, string) {
	if shown > 1 {
		return family + " node addresses", family + " gateway"
	}
	return "Node addresses", "Gateway"
}

func (s *Settings) checkFamilyAddresses(p *problems, family string) familyNet {
	label, gatewayLabel := familyLabels(family, len(s.Families()))
	example := "192.0.2.11/24"
	if family == familyIPv6 {
		example = "2001:db8::11/64"
	}
	gateway, err := netip.ParseAddr(s.gatewayOf(family))
	if err != nil || !inFamily(gateway, family) {
		p.addf("%s: an %s address", gatewayLabel, family)
		gateway = netip.Addr{}
	}
	out := familyNet{family: family, gateway: gateway, nodes: map[netip.Addr]bool{}}
	addresses := s.addressesOf(family)
	if n := len(addresses); !slices.Contains(nodeCounts, n) {
		p.addf("%s: one, three or five for high availability", label)
	}
	for _, a := range addresses {
		prefix, err := netip.ParsePrefix(a)
		own := prefix.Addr() == prefix.Masked().Addr()
		switch {
		case err != nil || !inFamily(prefix.Addr(), family) || prefix.Bits() == 0:
			p.addf("%s: %s is no %s address with its prefix length, such as %s", label, a, family, example)
			continue
		case family == familyIPv4 && prefix.Bits() < 31 && (own || prefix.Addr() == lastAddr(prefix)):
			p.addf("%s: %s is its network's own or broadcast address", label, a)
		case family == familyIPv6 && prefix.Bits() < 127 && own:
			p.addf("%s: %s is its network's own address", label, a)
		case out.nodes[prefix.Addr()]:
			p.addf("%s: %s is listed twice", label, a)
		case gateway.IsValid() && !gatewayReaches(prefix, gateway):
			p.addf("%s: %s is outside the gateway's network", label, a)
		case out.network.IsValid() && prefix.Masked() != out.network:
			p.addf("%s: %s is in another network than %s", label, a, out.network)
		}
		out.nodes[prefix.Addr()] = true
		if !out.network.IsValid() {
			out.network = prefix.Masked()
		}
	}
	return out
}

func changesAddresses(now, was []string) bool {
	return len(now) < len(was) || !slices.Equal(now[:len(was)], was)
}

func (s *Settings) checkAPIAddress(p *problems, primary *familyNet) {
	switch api, err := netip.ParseAddr(s.APIAddress); {
	case err != nil || !inFamily(api, primary.family):
		p.addf("API address: an %s address", primary.family)
	case primary.nodes[api] || api == primary.gateway:
		p.addf("API address: unused, neither a node address nor the gateway")
	case primary.network.IsValid() && !primary.network.Contains(api):
		p.addf("API address: inside the nodes' network, %s", primary.network)
	}
}

func (s *Settings) checkServers(p *problems, families []string) {
	if len(s.DNSServers) == 0 {
		p.addf("DNS servers: at least one")
	}
	for _, d := range s.DNSServers {
		a, err := netip.ParseAddr(d)
		switch {
		case err != nil || a.Zone() != "":
			p.addf("DNS servers: %s is no IP address", d)
		case families != nil && !slices.ContainsFunc(families, func(f string) bool { return inFamily(a, f) }):
			p.addf("DNS servers: %s is of an address family the cluster does not have", d)
		}
	}
	if len(families) == maxFamilies {
		for _, f := range families {
			if !slices.ContainsFunc(s.DNSServers, func(d string) bool { a, err := netip.ParseAddr(d); return err == nil && inFamily(a, f) }) {
				p.addf("DNS servers: at least one %s address, as the cluster has both families", f)
			}
		}
	}
	if len(s.WorkloadDatastores) == 0 || len(s.WorkloadBridges) == 0 {
		p.addf("What clusters may use: at least one storage and one bridge")
	}
	for _, b := range s.WorkloadBridges {
		if !bridgeRef.MatchString(b) {
			p.addf("What clusters may use: %q is no bridge, write a VNet as zone/vnet", b)
		}
	}
	s.checkSearchDomains(p)
	s.checkTimeServers(p)
}

const maxSearchDomains = 6

func (s *Settings) checkSearchDomains(p *problems) {
	if len(s.SearchDomains) > maxSearchDomains {
		p.addf("Search domains: at most %d", maxSearchDomains)
	}
	seen := map[string]bool{}
	for _, d := range s.SearchDomains {
		switch {
		case seen[d]:
			p.addf("Search domains: %s is listed twice", d)
		case !provisioner.ValidHostName(d) || strings.HasSuffix(d, "."):
			p.addf("Search domains: %q is no domain name", d)
		}
		seen[d] = true
	}
}

func (s *Settings) timeServers(host []string) []string {
	if len(s.TimeServers) > 0 {
		return s.TimeServers
	}
	return host
}

func (s *Settings) checkTimeServers(p *problems) {
	seen := map[string]bool{}
	for _, t := range s.TimeServers {
		switch problem := provisioner.TimeServerProblem(t); {
		case seen[t]:
			p.addf("Time servers: %s is listed twice", t)
		case problem != "":
			p.addf("Time servers: %s", problem)
		}
		seen[t] = true
	}
}

func (s *Settings) checkSubnets(p *problems, families []string) {
	sets := [...]rangeSet{
		{"Pod ranges", s.PodSubnets, minIPv6PodBits, maxIPv6PodBits},
		{"Service ranges", s.ServiceSubnets, minIPv6ServiceBits, maxIPv6ServiceBits},
	}
	valid := true
	for i := range sets {
		valid = sets[i].check(p, families) && valid
	}
	if !valid {
		return
	}
	reserved, err := s.reserved()
	if err != nil {
		return
	}
	for _, r := range sets[0].ranges {
		prefix := netip.MustParsePrefix(r)
		for _, other := range s.ServiceSubnets {
			if prefix.Overlaps(netip.MustParsePrefix(other)) {
				p.addf("%s: %s overlaps the service range %s", sets[0].label, r, other)
			}
		}
	}
	for i := range sets {
		for _, r := range sets[i].ranges {
			prefix := netip.MustParsePrefix(r)
			for _, t := range reserved {
				if prefix.Overlaps(t.prefix) {
					p.addf("%s: %s overlaps %s, which Talos would drop node addresses in", sets[i].label, r, t.what)
				}
			}
		}
	}
}

type rangeSet struct {
	label            string
	ranges           []string
	minBits, maxBits int
}

func (r *rangeSet) check(p *problems, families []string) bool {
	if len(r.ranges) == 0 {
		return true
	}
	valid := true
	if families != nil && len(r.ranges) != len(families) {
		p.addf("%s: one per address family, in this order: %s", r.label, strings.Join(families, ", "))
		valid = false
	}
	for i, c := range r.ranges {
		family, example := familyIPv4, "10.244.0.0/16"
		if i < len(families) {
			family = families[i]
		}
		if family == familyIPv6 {
			example = "fd5e:4b1c:9a20::/56"
		}
		prefix, err := netip.ParsePrefix(c)
		switch {
		case err != nil || prefix != prefix.Masked():
			p.addf("%s: %s is no network such as %s, without host bits", r.label, c, example)
		case i < len(families) && !inFamily(prefix.Addr(), family):
			p.addf("%s: %s is no %s network, and the ranges come one per family in this order: %s", r.label, c, family, strings.Join(families, ", "))
		case prefix.Addr().Is6() && (prefix.Bits() < r.minBits || prefix.Bits() > r.maxBits):
			p.addf("%s: %s is /%d, and an IPv6 range is /%d to /%d", r.label, c, prefix.Bits(), r.minBits, r.maxBits)
		default:
			continue
		}
		valid = false
	}
	return valid
}

func (s *Settings) checkMirrors(p *problems) {
	for _, registry := range slices.Sorted(maps.Keys(s.RegistryMirrors)) {
		if strings.TrimSpace(registry) == "" || strings.ContainsAny(registry, "/ ") {
			p.addf("Registry mirrors: %q is no registry host name", registry)
		}
		for _, e := range s.RegistryMirrors[registry] {
			if u, err := url.Parse(e); err != nil || (u.Scheme != schemeHTTPS && u.Scheme != schemeHTTP) || u.Host == "" {
				p.addf("Registry mirrors: %s is no http:// or https:// URL", e)
			}
		}
	}
}

func (s *Settings) checkNamespaces(p *problems) {
	for i, ns := range s.ExtraClusterNamespaces {
		if err := provisioner.ValidExtraNamespace(ns); err != nil {
			p.addf("Namespaces for clusters: %s", err)
		} else if slices.Contains(s.ExtraClusterNamespaces[:i], ns) {
			p.addf("Namespaces for clusters: %s is named twice", ns)
		}
	}
}

func (s *Settings) ranges() (subnets, error) {
	reserved, err := s.reserved()
	if err != nil {
		return subnets{}, err
	}
	taken := make([]netip.Prefix, 0, len(reserved))
	for _, r := range reserved {
		taken = append(taken, r.prefix)
	}
	pick := func(set []string, candidates map[string][]string, what string) ([]string, error) {
		if len(set) > 0 {
			return set, nil
		}
		var out []string
	families:
		for _, family := range s.Families() {
			for _, c := range candidates[family] {
				prefix := netip.MustParsePrefix(c)
				if !slices.ContainsFunc(taken, prefix.Overlaps) {
					taken = append(taken, prefix)
					out = append(out, c)
					continue families
				}
			}
			return nil, fmt.Errorf("every %s range Kubehenge tries overlaps the nodes' network. Set the %s ranges under Advanced", what, what)
		}
		return out, nil
	}
	pods, err := pick(s.PodSubnets, podCandidates, "pod")
	if err != nil {
		return subnets{}, err
	}
	services, err := pick(s.ServiceSubnets, serviceCandidates, "service")
	if err != nil {
		return subnets{}, err
	}
	return subnets{pods: pods, services: services}, nil
}

func (s *Settings) reserved() ([]place, error) {
	var out []place
	for _, family := range s.Families() {
		for _, a := range s.addressesOf(family) {
			prefix, err := netip.ParsePrefix(a)
			if err != nil {
				return nil, fmt.Errorf("node address %s: %w", a, err)
			}
			out = append(out, place{prefix.Masked(), fmt.Sprintf("the nodes' network %s", prefix.Masked())})
		}
	}
	hosts := []struct{ what, address string }{{"the API address", s.APIAddress}}
	for _, family := range s.Families() {
		hosts = append(hosts, struct{ what, address string }{"the gateway", s.gatewayOf(family)})
	}
	for _, h := range hosts {
		ip, err := netip.ParseAddr(h.address)
		if err != nil {
			return nil, fmt.Errorf("%s is not an IP address", h.address)
		}
		out = append(out, place{netip.PrefixFrom(ip, ip.BitLen()), fmt.Sprintf("%s %s", h.what, ip)})
	}
	return out, nil
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	hostBits := p.Addr().BitLen() - p.Bits()
	binary.BigEndian.PutUint32(b[:], binary.BigEndian.Uint32(b[:])|(uint32(1)<<hostBits-1))
	return netip.AddrFrom4(b)
}

func (s *Settings) change(changes []func(*Settings)) {
	for _, change := range changes {
		change(s)
	}
}
