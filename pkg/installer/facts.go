package installer

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// Storage is a storage of the node that takes a kind of content.
type Storage struct {
	Name    string
	Type    string
	FreeKiB int64
	rank    int
}

// Appliance is an installed Kubehenge container.
type Appliance struct {
	ID   string
	Node string
}

// Facts is everything detected on the node before the first question.
type Facts struct {
	Node          string
	FQDN          string
	Bridges       []string
	Networks      []Network
	DefaultBridge string
	// DefaultVLAN is the tag of the VLAN device (such as vmbr0.20) the default route leaves by.
	DefaultVLAN string
	// VLANFromRoute is set when the container's VLAN was taken from that device.
	VLANFromRoute bool
	// NodeDHCP is whether the node's own bridge address comes from DHCP, which is the best
	// sign that its network has a DHCP server.
	NodeDHCP bool
	// Prefix and Gateway are the IPv4 subnet and gateway. Prefix6 and Gateway6 are the IPv6 ones,
	// read only where the network has no IPv4 subnet.
	Prefix   netip.Prefix
	Gateway  string
	Prefix6  netip.Prefix
	Gateway6 string
	// GatewayFrom says where Gateway was read, empty for none.
	GatewayFrom string
	// RouteGateway is the gateway of this node's own default route, whichever network the container
	// goes on.
	RouteGateway string
	// Device is what the node asks the container's network through, and NodeHolds whether it holds an
	// address there of its own.
	Device    string
	NodeHolds bool
	DNS       []string
	// TimeServers are the time servers this node keeps its clock with, empty where it uses only the
	// public default pools.
	TimeServers      []string
	LoopbackDNSOnly  bool
	RootStorages     []Storage
	ShortRoot        string
	TemplateStorages []Storage
	TemplateHeld     string
	NextID           string
	Existing         []Appliance
	SuggestedIP      string
	SuggestedCheck   AddrCheck
	Candidates       []APICandidate
	Members          []Member
	// Quorate is what Quorate answered while detecting.
	Quorate bool
	// TemplateTight holds the storages that take templates but have under 200 MiB free.
	TemplateTight []Storage
	// TemplateShort is set when TemplateStorages are all short of room, the one with the most free first.
	TemplateShort bool
}

// Member is an address of one of the cluster's nodes.
type Member struct {
	Address string
	Node    string
}

// Node reads and changes one Proxmox VE node.
type Node struct {
	Exec Exec
	// Root is prepended to the node's file paths, empty on a real node.
	Root string
	// Hostname is the node's short name.
	Hostname string
	// LookupHost resolves a name, as the node's resolver does.
	LookupHost func(ctx context.Context, name string) ([]string, error)
	// Dial returns the certificates the API at host:port serves.
	Dial func(ctx context.Context, host, port string) ([]*x509.Certificate, error)
	// Probe sends an ARP probe for an address on a device and reports whether anything answered.
	Probe func(ctx context.Context, dev string, target netip.Addr) (bool, error)
}

// workKiB is what OpenTofu's archive and its copy need beside the release that install.sh unpacked
// in the same TMPDIR after its own check for 1 GiB.
const workKiB = 524288

const (
	rootDiskKiB  = 9437184
	templateKiB  = 204800
	clusterCA    = "/etc/pve/pve-root-ca.pem"
	systemCA     = "/etc/ssl/certs/ca-certificates.crt"
	resolvConf   = "/etc/resolv.conf"
	chronyConf   = "/etc/chrony/chrony.conf"
	chronyDir    = "/etc/chrony/sources.d"
	interfaces   = "/etc/network/interfaces"
	pveServedPEM = "/etc/pve/local/pveproxy-ssl.pem"
	pveNodePEM   = "/etc/pve/local/pve-ssl.pem"
)

var storageRank = map[string]int{"zfspool": rankLocal, "lvmthin": rankLocal, "lvm": rankLocal, "rbd": rankLocal, "dir": rankDir, "btrfs": rankDir, "nfs": rankNFS, "cifs": rankCIFS, "cephfs": rankCeph}

// Storages lists the enabled, active storages that take the content and have that much free,
// best first: local block storage, then directories, NFS, CIFS, CephFS and the rest, and within a
// kind the most free space. A share is slower and goes away with its network.
func (n *Node) Storages(ctx context.Context, content string, leastKiB int64) ([]Storage, []Storage, error) {
	out, err := n.run(ctx, "pvesm", "status", "--content", content, "--enabled", "1")
	if err != nil {
		return nil, nil, err
	}
	var fit, short []Storage
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i, line := range lines {
		f := strings.Fields(line)
		if i == 0 || len(f) < 6 || f[2] != "active" {
			continue
		}
		free, convErr := strconv.ParseInt(f[5], 10, 64)
		if convErr != nil {
			continue
		}
		rank, ok := storageRank[f[1]]
		if !ok {
			rank = 6
		}
		s := Storage{Name: f[0], Type: f[1], FreeKiB: free, rank: rank}
		if free >= leastKiB {
			fit = append(fit, s)
		} else {
			short = append(short, s)
		}
	}
	// Where none has the room asked for, the one with the most free is the least short.
	slices.SortStableFunc(short, func(a, b Storage) int { return cmp.Compare(b.FreeKiB, a.FreeKiB) })
	slices.SortStableFunc(fit, func(a, b Storage) int {
		if a.rank != b.rank {
			return cmp.Compare(a.rank, b.rank)
		}
		return cmp.Compare(b.FreeKiB, a.FreeKiB)
	})
	return fit, short, nil
}

// FreeText formats a storage's free space.
func (s Storage) FreeText() string { return fmt.Sprintf("%.1f GiB free", float64(s.FreeKiB)/kibPerGiB) }

func jsonList(out string) []map[string]any {
	var list []map[string]any
	_ = json.Unmarshal([]byte(out), &list)
	return list
}

func str(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatInt(int64(v), 10)
	}
	return ""
}

var (
	viaDevRE  = regexp.MustCompile(`^default via (\S+)(?: dev (\S+))?`)
	devRE     = regexp.MustCompile(`\bdev (\S+)`)
	inetRE    = regexp.MustCompile(`\binet (\S+)`)
	inet6RE   = regexp.MustCompile(`\binet6 (\S+)`)
	nameserRE = regexp.MustCompile(`^nameserver\s+(\S+)`)
	chronySRE = regexp.MustCompile(`^(?:server|pool|peer)\s+(\S+)`)
)

// ApplianceContainers lists the containers of the cluster tagged kubehenge.
func (n *Node) ApplianceContainers(ctx context.Context) []Appliance {
	out, err := n.run(ctx, "pvesh", "get", "/cluster/resources", "--type", "vm", "--output-format", "json")
	if err != nil {
		return nil
	}
	var found []Appliance
	for _, m := range jsonList(out) {
		if str(m, "type") != "lxc" {
			continue
		}
		for tag := range strings.SplitSeq(str(m, "tags"), ";") {
			if tag == "kubehenge" {
				found = append(found, Appliance{ID: str(m, "vmid"), Node: str(m, "node")})
			}
		}
	}
	return found
}

// ManagementRuns reports whether the cluster holds VMs of a management cluster: one in its pool, or
// the backup VM.
func (n *Node) ManagementRuns(ctx context.Context) bool {
	out, err := n.run(ctx, "pvesh", "get", "/cluster/resources", "--type", "vm", "--output-format", "json")
	if err != nil {
		return false
	}
	for _, m := range jsonList(out) {
		if str(m, "pool") == "kubehenge-management" || str(m, "name") == "kubehenge-backups" {
			return true
		}
	}
	return false
}

// IDFree reports whether Proxmox VE takes the id for a new guest.
func (n *Node) IDFree(ctx context.Context, id string) bool {
	return n.IDRefusal(ctx, id) == ""
}

// IDRefusal is Proxmox VE's reason against the id for a new guest, empty when it takes it.
func (n *Node) IDRefusal(ctx context.Context, id string) string {
	_, err := n.run(ctx, "pvesh", "get", "/cluster/nextid", "--vmid", id)
	if err == nil {
		return ""
	}
	if ce, ok := errors.AsType[*CmdError](err); ok {
		for line := range strings.SplitSeq(ce.Stderr, "\n") {
			if reason, found := strings.CutPrefix(strings.TrimSpace(line), "vmid: "); found {
				return reason
			}
		}
	}
	return err.Error()
}

// TemplateHeld returns the storage that already holds the container template, if one does.
func (n *Node) TemplateHeld(ctx context.Context, storages []Storage, template string) string {
	for _, s := range storages {
		out, err := n.run(ctx, "pvesm", "list", s.Name, "--content", "vztmpl")
		if err == nil && strings.Contains(out, "vztmpl/"+template+" ") {
			return s.Name
		}
	}
	return ""
}

// Quorate reports whether this node can change the cluster's configuration. A node in no
// cluster always can.
func (n *Node) Quorate(ctx context.Context) bool {
	out, err := n.run(ctx, "pvecm", "status")
	if err != nil {
		out = ""
	}
	if regexp.MustCompile(`(?m)^Quorate:\s+Yes`).MatchString(out) {
		return true
	}
	_, statErr := os.Stat(n.path("/etc/pve/corosync.conf"))
	return strings.TrimSpace(out) == "" && errors.Is(statErr, os.ErrNotExist)
}

// parallel runs the functions at once and returns when all have. Each writes only its own results, and
// each command in them ends with the context.
func parallel(fns ...func()) {
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Go(fn)
	}
	wg.Wait()
}

// Detect gathers the facts the questions rest on. It changes nothing. Every Proxmox VE command costs
// seconds of start-up, so the ones that need no answer of another run at once.
func (n *Node) Detect(ctx context.Context, cfg *Config) (*Facts, error) {
	f := &Facts{Node: n.Hostname}
	var (
		fqdn                    string
		networks                []Network
		gw, dev                 string
		nextID                  string
		existing                []Appliance
		members                 []Member
		quorate                 bool
		rootStorages, rootShort []Storage
		roomy, tight            []Storage
		rootErr, templateErr    error
	)
	parallel(
		func() {
			if out, err := n.run(ctx, "hostname", "-f"); err == nil {
				fqdn = strings.ToLower(strings.TrimSpace(out))
			}
		},
		func() { networks = n.networks(ctx) },
		func() { gw, dev = n.defaultRoute(ctx) },
		func() { rootStorages, rootShort, rootErr = n.Storages(ctx, "rootdir", rootDiskKiB) },
		func() { roomy, tight, templateErr = n.Storages(ctx, "vztmpl", templateKiB) },
		func() {
			if out, err := n.run(ctx, "pvesh", "get", "/cluster/nextid"); err == nil {
				nextID = strings.Trim(strings.TrimSpace(out), `"`)
			}
		},
		func() { existing = n.ApplianceContainers(ctx) },
		func() { members = n.clusterAddresses(ctx) },
		func() { quorate = n.Quorate(ctx) },
	)
	f.FQDN = fqdn
	f.Networks = networks
	f.Bridges = networkNames(f.Networks)
	f.RouteGateway = gw
	f.DefaultBridge = pickDefaultBridge(f.Bridges, dev)
	if bridge, tag := vlanOfDevice(f.Bridges, dev); bridge != "" {
		f.DefaultBridge, f.DefaultVLAN = bridge, tag
		if cfg.Bridge == "" && cfg.VLAN == "" {
			cfg.VLAN, f.VLANFromRoute = tag, true
		}
	} else if bridge, tag := n.ovsPortOfDevice(ctx, f.Bridges, dev); bridge != "" {
		f.DefaultBridge, f.DefaultVLAN = bridge, tag
		if tag != "" && cfg.Bridge == "" && cfg.VLAN == "" {
			cfg.VLAN, f.VLANFromRoute = tag, true
		}
	}
	f.DNS, f.LoopbackDNSOnly = n.resolvers()
	f.TimeServers = n.timeServers()
	if rootErr != nil {
		return nil, fmt.Errorf("listing storages: %w", rootErr)
	}
	f.RootStorages = rootStorages
	f.ShortRoot = shortText(rootShort)
	if templateErr != nil {
		return nil, fmt.Errorf("listing storages: %w", templateErr)
	}
	// A storage with no room for the template is offered only where none has, so its own error
	// names the shortage.
	f.TemplateStorages, f.TemplateTight = roomy, tight
	if len(roomy) == 0 {
		f.TemplateStorages, f.TemplateShort = tight, len(tight) > 0
	}
	f.NextID = nextID
	f.Existing = existing
	f.Quorate = quorate
	bridge := cfg.Bridge
	if bridge == "" {
		bridge = f.DefaultBridge
	}
	// The template check and the network's own reads, the address probe among them, need only the
	// storages and the bridge, so they run together.
	held := func() { f.TemplateHeld = n.TemplateHeld(ctx, append(slices.Clone(roomy), tight...), Template) }
	if bridge == "" {
		held()
		return f, nil
	}
	f.Members = members
	parallel(held, func() { n.refreshNetwork(ctx, f, bridge, cfg.VLAN) })
	return f, nil
}

// vlanOfDevice splits a VLAN device such as vmbr0.20 into the bridge it sits on and its tag. Both
// are empty for any other device.
func vlanOfDevice(bridges []string, dev string) (string, string) {
	i := strings.LastIndex(dev, ".")
	if i <= 0 || !slices.Contains(bridges, dev[:i]) || !inRange(dev[i+1:], 1, vlanMax) {
		return "", ""
	}
	return dev[:i], dev[i+1:]
}

func shortText(short []Storage) string {
	parts := make([]string, 0, len(short))
	for _, s := range short {
		parts = append(parts, fmt.Sprintf("%s (%s)", s.Name, s.FreeText()))
	}
	return strings.Join(parts, ", ")
}

// pickDefaultBridge returns the bridge holding the default route, else vmbr0 where it exists.
func pickDefaultBridge(bridges []string, routeDev string) string {
	for _, want := range []string{routeDev, "vmbr0"} {
		for _, b := range bridges {
			if want != "" && b == want {
				return b
			}
		}
	}
	return ""
}

// SuggestAddress returns a free-looking address in the subnet of the device, empty for none, and how
// it was checked. It walks down from the top of the subnet, past the gateway, the node and every
// neighbour that holds its address now. The check settles the ones the node only remembers.
func (n *Node) SuggestAddress(ctx context.Context, dev string, f *Facts) (string, AddrCheck) {
	prefix := f.Prefix.Masked()
	if !prefix.Addr().Is4() || prefix.Bits() > maxSuggestBits {
		return "", AddrCheck{}
	}
	skip := map[netip.Addr]bool{f.Prefix.Addr(): true}
	if g, err := netip.ParseAddr(f.Gateway); err == nil {
		skip[g] = true
	}
	if out, err := n.run(ctx, "ip", "-4", "neigh", "show", "dev", dev); err == nil {
		for line := range strings.SplitSeq(out, "\n") {
			if fields := strings.Fields(line); len(fields) > 1 && neighbourHolds(fields[len(fields)-1]) {
				if a, err := netip.ParseAddr(fields[0]); err == nil {
					skip[a] = true
				}
			}
		}
	}
	last := lastAddress(prefix).Prev()
	tries := 0
	for a := last; prefix.Contains(a) && tries < 64; a = a.Prev() {
		if skip[a] {
			continue
		}
		tries++
		if check := n.CheckAddress(ctx, a.String(), Link{dev, f.Gateway, f.NodeHolds}); !check.Taken() {
			return a.String(), check
		}
	}
	return "", AddrCheck{}
}

// ovsPortOfDevice maps an Open vSwitch internal port that carries the node's address, such as vlan20,
// to its bridge and tag (empty for an untagged port). Both are empty for any other device.
func (n *Node) ovsPortOfDevice(ctx context.Context, bridges []string, dev string) (string, string) {
	if dev == "" || slices.Contains(bridges, dev) {
		return "", ""
	}
	out, err := n.run(ctx, "pvesh", "get", "/nodes/"+n.Hostname+"/network", "--output-format", "json")
	if err != nil {
		return "", ""
	}
	for _, m := range jsonList(out) {
		if str(m, "type") == "OVSIntPort" && str(m, "iface") == dev && slices.Contains(bridges, str(m, "ovs_bridge")) {
			return str(m, "ovs_bridge"), str(m, "ovs_tag")
		}
	}
	return "", ""
}

func (n *Node) path(p string) string { return filepath.Join(n.Root, p) }

func (n *Node) readFile(p string) ([]byte, error) {
	data, err := os.ReadFile(n.path(p))
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}
	return data, nil
}

func (n *Node) run(ctx context.Context, name string, args ...string) (string, error) {
	return n.Exec.Run(ctx, name, args...) //nolint:wrapcheck // the caller names the command, and CmdError carries it.
}

func (n *Node) defaultRoute(ctx context.Context) (string, string) {
	out, err := n.run(ctx, "ip", "-4", "route", "show", "default")
	if err != nil {
		return "", ""
	}
	for line := range strings.SplitSeq(out, "\n") {
		if m := viaDevRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			dev := ""
			if d := devRE.FindStringSubmatch(line); d != nil {
				dev = d[1]
			}
			return m[1], dev
		}
	}
	return "", ""
}

// bridgeAddress4 is the node's IPv4 address on the bridge, with its prefix.
func (n *Node) bridgeAddress4(ctx context.Context, bridge string) netip.Prefix {
	out, err := n.run(ctx, "ip", "-4", "-o", "addr", "show", "dev", bridge)
	if err != nil {
		return netip.Prefix{}
	}
	if m := inetRE.FindStringSubmatch(out); m != nil {
		p, _ := netip.ParsePrefix(m[1])
		return p
	}
	return netip.Prefix{}
}

var mtuRE = regexp.MustCompile(`\bmtu (\d+)`)

// bridgeMTU is the MTU of the bridge, 0 where it cannot be read.
func (n *Node) bridgeMTU(ctx context.Context, bridge string) int {
	out, err := n.run(ctx, "ip", "-o", "link", "show", "dev", bridge)
	if err != nil {
		return 0
	}
	if m := mtuRE.FindStringSubmatch(out); m != nil {
		v, _ := strconv.Atoi(m[1])
		return v
	}
	return 0
}

// bridgeAddress6 is the node's global IPv6 address on the bridge, with its prefix.
func (n *Node) bridgeAddress6(ctx context.Context, bridge string) netip.Prefix {
	out, err := n.run(ctx, "ip", "-6", "-o", "addr", "show", "dev", bridge, "scope", "global")
	if err != nil {
		return netip.Prefix{}
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, "temporary") || strings.Contains(line, "deprecated") || strings.Contains(line, "tentative") {
			continue
		}
		if m := inet6RE.FindStringSubmatch(line); m != nil {
			if p, err := netip.ParsePrefix(m[1]); err == nil {
				return p
			}
		}
	}
	return netip.Prefix{}
}

// bridgeIsDHCP reports whether /etc/network/interfaces configures the bridge by DHCP.
func (n *Node) bridgeIsDHCP(bridge string) bool {
	data, err := n.readFile(interfaces)
	if err != nil {
		return false
	}
	re := regexp.MustCompile(`(?m)^\s*iface\s+` + regexp.QuoteMeta(bridge) + `\s+inet\s+dhcp\b`)
	return re.Match(data)
}

var vlanAwareRE = regexp.MustCompile(`(?m)^\s*bridge[-_]vlan[-_]aware\s+(yes|1|true|on)\b`)

// bridgeVLANAware reports whether the bridge carries VLAN tags on its own ports: from Proxmox VE's
// view of the node's network, else of the SDN VNet, else from /etc/network/interfaces and the
// files it sources. A bridge no source shows as aware is not.
func (n *Node) bridgeVLANAware(ctx context.Context, bridge string) bool {
	if out, err := n.run(ctx, "pvesh", "get", "/nodes/"+n.Hostname+"/network/"+bridge, "--output-format", "json"); err == nil {
		if aware, known := vlanAwareFromJSON(out); known {
			return aware
		}
	}
	if out, err := n.run(ctx, "pvesh", "get", "/cluster/sdn/vnets/"+bridge, "--output-format", "json"); err == nil {
		var vnet map[string]any
		if json.Unmarshal([]byte(out), &vnet) == nil && str(vnet, "vnet") == bridge {
			aware, _ := flagOn(vnet["vlanaware"])
			return aware
		}
	}
	return n.vlanAwareInFiles(interfaces, bridge, map[string]bool{})
}

// vlanAwareFromJSON reads Proxmox VE's description of one interface. It is unknown when the text
// describes no interface. An Open vSwitch bridge carries tags on its ports and has no VLAN-aware
// setting.
func vlanAwareFromJSON(out string) (bool, bool) {
	var conf map[string]any
	if json.Unmarshal([]byte(out), &conf) != nil {
		return false, false
	}
	if str(conf, "type") == "OVSBridge" {
		return true, true
	}
	if aware, set := flagOn(conf["bridge_vlan_aware"]); set {
		return aware, true
	}
	_, described := conf["iface"]
	return false, described
}

// flagOn reads a Proxmox VE boolean, which its API gives as a number, a boolean or a string. The
// second result is false when the value is missing.
func flagOn(v any) (bool, bool) {
	switch v := v.(type) {
	case float64:
		return v != 0, true
	case bool:
		return v, true
	case string:
		return v == "1" || v == "yes" || v == "true", true
	}
	return false, false
}

// vlanAwareInFiles reports whether the bridge's stanza turns VLAN filtering on or makes it an Open
// vSwitch bridge, in the file or one it sources, such as interfaces.d/sdn with the SDN's VNets.
func (n *Node) vlanAwareInFiles(file, bridge string, seen map[string]bool) bool {
	if seen[file] {
		return false
	}
	seen[file] = true
	data, err := n.readFile(file)
	if err != nil {
		return false
	}
	aware, sources := vlanAwareInFile(string(data), bridge)
	if aware {
		return true
	}
	for _, pattern := range sources {
		if !strings.HasPrefix(pattern, "/") {
			pattern = path.Join(path.Dir(file), pattern)
		}
		for _, f := range n.glob(pattern) {
			if n.vlanAwareInFiles(f, bridge, seen) {
				return true
			}
		}
	}
	return false
}

// glob lists the node's files that match the pattern, as paths on the node.
func (n *Node) glob(pattern string) []string {
	matches, _ := filepath.Glob(n.path(pattern))
	var list []string
	for _, m := range matches {
		if n.Root != "" {
			rel, err := filepath.Rel(n.Root, m)
			if err != nil {
				continue
			}
			m = "/" + filepath.ToSlash(rel)
		}
		list = append(list, m)
	}
	return list
}

var ovsBridgeRE = regexp.MustCompile(`^\s*ovs_type\s+OVSBridge\b`)

// vlanAwareInFile reports whether the bridge's stanza in an interfaces file turns VLAN filtering
// on or makes it an Open vSwitch bridge, and lists the files the text sources.
func vlanAwareInFile(data, bridge string) (bool, []string) {
	stanza := false
	var sources []string
	for line := range strings.SplitSeq(data, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "iface" {
			stanza = f[1] == bridge
			continue
		}
		if len(f) >= 2 && f[0] == "source" {
			sources = append(sources, f[1:]...)
		}
		if len(f) > 0 && (f[0] == "auto" || strings.HasPrefix(f[0], "allow-") || f[0] == "source") {
			stanza = false
			continue
		}
		if stanza && (vlanAwareRE.MatchString(line) || ovsBridgeRE.MatchString(line)) {
			return true, nil
		}
	}
	return false, sources
}

// timeServers are the servers and pools in chrony's configuration and its sources.d files, which
// the nodes of a site without internet are given too. Debian's own pools are left out, as Talos's
// default is a public pool as well.
func (n *Node) timeServers() []string {
	files := []string{chronyConf}
	if entries, err := os.ReadDir(n.path(chronyDir)); err == nil {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".sources") {
				files = append(files, path.Join(chronyDir, e.Name()))
			}
		}
	}
	var servers []string
	for _, file := range files {
		data, err := n.readFile(file)
		if err != nil {
			continue
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			m := chronySRE.FindStringSubmatch(strings.TrimSpace(line))
			if len(m) < 2 || strings.HasSuffix(m[1], ".debian.pool.ntp.org") || provisioner.TimeServerProblem(m[1]) != "" || slices.Contains(servers, m[1]) {
				continue
			}
			servers = append(servers, m[1])
		}
	}
	return servers[:min(len(servers), provisioner.MaxTimeServers)]
}

func (n *Node) resolvers() ([]string, bool) {
	data, err := n.readFile(resolvConf)
	if err != nil {
		return nil, false
	}
	var all []string
	loopbackOnly := true
	for line := range strings.SplitSeq(string(data), "\n") {
		if m := nameserRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			all = append(all, m[1])
			if !strings.HasPrefix(m[1], "127.") && m[1] != "::1" {
				loopbackOnly = false
			}
		}
	}
	return all, loopbackOnly && len(all) > 0
}

// lastAddress is the highest address of the subnet, of either family.
func lastAddress(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/bitsPerByte] |= 1 << (bitsPerByte - 1 - i%bitsPerByte)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// clusterAddresses lists the addresses this node knows of the cluster's nodes: its own, and each
// other node's cluster address and those its name resolves to.
func (n *Node) clusterAddresses(ctx context.Context) []Member {
	seen := map[Member]bool{}
	var members []Member
	add := func(address, node string) {
		m := Member{Address: address, Node: node}
		if address != "" && !strings.HasPrefix(address, "127.") && !seen[m] {
			seen[m] = true
			members = append(members, m)
		}
	}
	n.ownAddresses(ctx, func(address string) { add(address, n.Hostname) })
	n.peerAddresses(ctx, add)
	return members
}

// ownAddresses reports the global addresses of this node's interfaces.
func (n *Node) ownAddresses(ctx context.Context, add func(address string)) {
	for _, args := range [][]string{{"-4", "-o", "addr", "show"}, {"-6", "-o", "addr", "show", "scope", "global"}} {
		out, err := n.run(ctx, "ip", args...)
		if err != nil {
			continue
		}
		re := inetRE
		if args[0] == "-6" {
			re = inet6RE
		}
		for line := range strings.SplitSeq(out, "\n") {
			if strings.Contains(line, "temporary") || strings.Contains(line, "deprecated") || strings.Contains(line, "tentative") {
				continue
			}
			m := re.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if p, perr := netip.ParsePrefix(m[1]); perr == nil {
				add(p.Addr().String())
			}
		}
	}
}

// peerAddresses reports the cluster address of every other node and the addresses its name
// resolves to.
func (n *Node) peerAddresses(ctx context.Context, add func(address, node string)) {
	out, err := n.run(ctx, "pvesh", "get", "/cluster/status", "--output-format", "json")
	if err != nil {
		return
	}
	for _, m := range jsonList(out) {
		name := str(m, "name")
		if str(m, "type") != "node" || str(m, "local") == "1" || name == "" {
			continue
		}
		add(str(m, "ip"), name)
		addrs, lerr := n.LookupHost(ctx, name)
		if lerr != nil {
			continue
		}
		for _, a := range addrs {
			if p, perr := netip.ParseAddr(a); perr == nil && !p.Is4In6() {
				add(p.String(), name)
			}
		}
	}
}
