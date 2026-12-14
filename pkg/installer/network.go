package installer

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// The kinds of network a container attaches to.
const (
	kindBridge = "bridge"
	kindOVS    = "Open vSwitch"
	kindVNet   = "VNet"
)

// Where a gateway was read, shown beside it.
const (
	gwFromVNet = "the VNet's subnet"
	gwFromNode = "this node's route on that network"
)

// Network is a bridge, an Open vSwitch bridge or an SDN VNet of the node.
type Network struct {
	Name  string
	Kind  string
	Zone  string
	Tag   string
	Alias string
	// Subnet is the subnet of the network where it is known, IPv4 first: the node's own address on
	// a bridge, the first subnet of a VNet.
	Subnet netip.Prefix
	// VLANAware is whether the network carries VLAN tags of its own.
	VLANAware bool
}

// Label is the network's line in the list the user picks from.
func (n *Network) Label() string {
	parts := []string{n.Name, n.Kind}
	if n.Zone != "" {
		parts = append(parts, "zone "+n.Zone)
	}
	if n.Tag != "" {
		parts = append(parts, "tag "+n.Tag)
	}
	if n.Subnet.IsValid() {
		parts = append(parts, "subnet "+n.Subnet.String())
	}
	if n.Alias != "" {
		parts = append(parts, "alias "+n.Alias)
	}
	return strings.Join(parts, ", ")
}

// VLANOffered reports whether the container's VLAN is asked for on this network. A VNet is bound
// to its own tag unless it is VLAN aware.
func (n *Network) VLANOffered() bool { return n.Kind != kindVNet || n.VLANAware }

// networkNames lists the names of the networks.
func networkNames(list []Network) []string {
	names := make([]string, len(list))
	for i, n := range list {
		names[i] = n.Name
	}
	return names
}

// networks lists the bridges, Open vSwitch bridges and SDN VNets a container can attach to.
func (n *Node) networks(ctx context.Context) []Network {
	var hostOut, vnetOut, appliedOut, zoneOut string
	var hostErr, vnetErr, appliedErr, zoneErr error
	parallel(
		func() {
			hostOut, hostErr = n.run(ctx, "pvesh", "get", "/nodes/"+n.Hostname+"/network", "--output-format", "json")
		},
		// Where SDN is not set up, the call fails and there are none.
		func() { vnetOut, vnetErr = n.run(ctx, "pvesh", "get", "/cluster/sdn/vnets", "--output-format", "json") },
		// The running configuration is what is applied. Where it cannot be read, no VNet is left out.
		func() {
			appliedOut, appliedErr = n.run(ctx, "pvesh", "get", "/cluster/sdn/vnets", "--running", "1", "--output-format", "json")
		},
		func() {
			zoneOut, zoneErr = n.run(ctx, "pvesh", "get", "/cluster/sdn/zones", "--running", "1", "--output-format", "json")
		},
	)
	seen := map[string]bool{}
	var list []Network
	add := func(net Network) {
		if net.Name != "" && !seen[net.Name] {
			seen[net.Name] = true
			list = append(list, net)
		}
	}
	var vlanDevices []string
	if hostErr == nil {
		for _, m := range jsonList(hostOut) {
			switch str(m, "type") {
			case "vlan":
				vlanDevices = append(vlanDevices, str(m, "iface"))
			case "bridge":
				aware, _ := flagOn(m["bridge_vlan_aware"])
				add(Network{Name: str(m, "iface"), Kind: kindBridge, Subnet: n.bridgeSubnet(ctx, str(m, "iface")), VLANAware: aware})
			case "OVSBridge":
				_, addr := n.bridgeDevice(ctx, str(m, "iface"))
				add(Network{Name: str(m, "iface"), Kind: kindOVS, Subnet: addr.Masked(), VLANAware: true})
			}
		}
	}
	if vnetErr == nil {
		var applied, zones []map[string]any
		if appliedErr == nil {
			applied = jsonList(appliedOut)
		}
		if zoneErr == nil {
			zones = jsonList(zoneOut)
		}
		for _, m := range usableVNets(jsonList(vnetOut), applied, zones, appliedErr == nil, n.Hostname) {
			aware, _ := flagOn(m["vlanaware"])
			subnet, _ := n.vnetSubnet(ctx, str(m, "vnet"), netip.Addr.Is4)
			if !subnet.IsValid() {
				subnet, _ = n.vnetSubnet(ctx, str(m, "vnet"), netip.Addr.Is6)
			}
			add(Network{Name: str(m, "vnet"), Kind: kindVNet, Zone: str(m, "zone"), Tag: str(m, "tag"), Alias: str(m, "alias"), Subnet: subnet.Masked(), VLANAware: aware})
		}
	}
	n.vlanSubnets(ctx, list, vlanDevices)
	slices.SortFunc(list, func(a, b Network) int { return strings.Compare(a.Name, b.Name) })
	return list
}

// usableVNets are the VNets that are applied (where the running list was read) and whose zone
// reaches the host: a zone's nodes field is a comma-separated list, empty for all nodes.
func usableVNets(vnets, applied, zones []map[string]any, appliedRead bool, host string) []map[string]any {
	isApplied := map[string]bool{}
	for _, m := range applied {
		isApplied[str(m, "vnet")] = true
	}
	zoneNodes := map[string][]string{}
	for _, m := range zones {
		for node := range strings.SplitSeq(str(m, "nodes"), ",") {
			if node = strings.TrimSpace(node); node != "" {
				zoneNodes[str(m, "zone")] = append(zoneNodes[str(m, "zone")], node)
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(vnets), func(m map[string]any) bool {
		nodes := zoneNodes[str(m, "zone")]
		return appliedRead && !isApplied[str(m, "vnet")] || len(nodes) > 0 && !slices.Contains(nodes, host)
	})
}

// vlanSubnets gives a bridge with no address of its own the subnet of the VLAN device the node's
// address sits on, such as vmbr1.20 on vmbr1.
func (n *Node) vlanSubnets(ctx context.Context, list []Network, vlanDevices []string) {
	slices.Sort(vlanDevices)
	for i, net := range list {
		if net.Kind != kindBridge || net.Subnet.IsValid() {
			continue
		}
		for _, dev := range vlanDevices {
			if bridge, _ := vlanOfDevice([]string{net.Name}, dev); bridge == "" {
				continue
			}
			if p := n.bridgeAddress4(ctx, dev); p.IsValid() {
				list[i].Subnet = p.Masked()
				break
			}
		}
	}
}

// network returns the named network.
func (f *Facts) network(name string) (Network, bool) {
	for _, n := range f.Networks {
		if n.Name == name {
			return n, true
		}
	}
	return Network{}, false
}

// bridgeSubnet is the subnet of the node's own address on the bridge, IPv4 first.
func (n *Node) bridgeSubnet(ctx context.Context, bridge string) netip.Prefix {
	if p := n.bridgeAddress4(ctx, bridge); p.IsValid() {
		return p.Masked()
	}
	return n.bridgeAddress6(ctx, bridge).Masked()
}

// vnetSubnet is the first subnet of an SDN VNet whose address passes family (netip.Addr.Is4 or
// Is6), and its gateway, from the SDN's own configuration.
func (n *Node) vnetSubnet(ctx context.Context, vnet string, family func(netip.Addr) bool) (netip.Prefix, string) {
	out, err := n.run(ctx, "pvesh", "get", "/cluster/sdn/vnets/"+vnet+"/subnets", "--output-format", "json")
	if err != nil {
		return netip.Prefix{}, ""
	}
	for _, m := range jsonList(out) {
		p, perr := netip.ParsePrefix(subnetCIDR(m))
		if perr != nil || !family(p.Addr()) {
			continue
		}
		gw := str(m, "gateway")
		if _, gerr := netip.ParseAddr(gw); gerr != nil {
			gw = ""
		}
		return p, gw
	}
	return netip.Prefix{}, ""
}

// subnetCIDR reads a subnet's range from the SDN's answer, which names it by "cidr" or by
// "network" and "mask".
func subnetCIDR(m map[string]any) string {
	if c := str(m, "cidr"); c != "" {
		return c
	}
	if network, mask := str(m, "network"), str(m, "mask"); network != "" && mask != "" {
		return network + "/" + mask
	}
	return ""
}

// networkDevice is the device the node asks the container's network through: the bridge or VNet
// when no VLAN is given, else the bridge's VLAN device where the node has one, and then empty. The
// prefix is the node's own address on it, invalid where it holds none.
func (n *Node) networkDevice(ctx context.Context, bridge, vlan string) (string, netip.Prefix) {
	if vlan == "" {
		return n.bridgeDevice(ctx, bridge)
	}
	dev := bridge + "." + vlan
	if p := n.bridgeAddress4(ctx, dev); p.IsValid() {
		return dev, p
	}
	if dev, p := n.ovsPortDevice(ctx, bridge, vlan); p.IsValid() {
		return dev, p
	}
	return "", netip.Prefix{}
}

// bridgeDevice is the bridge with the node's address on it. An Open vSwitch bridge holds none of its
// own, the address sits on one of its untagged internal ports, which then is the device.
func (n *Node) bridgeDevice(ctx context.Context, bridge string) (string, netip.Prefix) {
	p := n.bridgeAddress4(ctx, bridge)
	if p.IsValid() {
		return bridge, p
	}
	if dev, ap := n.ovsPortDevice(ctx, bridge, ""); ap.IsValid() {
		return dev, ap
	}
	return bridge, p
}

// ovsPortDevice is the internal port of an Open vSwitch bridge that sits on the container's VLAN
// (no tag for no VLAN) with the node's address on it. Another tag is another network.
func (n *Node) ovsPortDevice(ctx context.Context, bridge, vlan string) (string, netip.Prefix) {
	out, err := n.run(ctx, "pvesh", "get", "/nodes/"+n.Hostname+"/network", "--output-format", "json")
	if err != nil {
		return "", netip.Prefix{}
	}
	for _, m := range jsonList(out) {
		if str(m, "type") != "OVSIntPort" || str(m, "ovs_bridge") != bridge || str(m, "ovs_tag") != vlan {
			continue
		}
		if ap := n.bridgeAddress4(ctx, str(m, "iface")); ap.IsValid() {
			return str(m, "iface"), ap
		}
	}
	return "", netip.Prefix{}
}

// deviceGateway is the default gateway the node's routes give the device.
func (n *Node) deviceGateway(ctx context.Context, family, dev string) string {
	out, err := n.run(ctx, "ip", family, "route", "show", "default", "dev", dev)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(out, "\n") {
		if m := viaDevRE.FindStringSubmatch(strings.TrimSpace(line)); len(m) > 2 && (m[2] == "" || m[2] == dev) {
			return m[1]
		}
	}
	return ""
}

// RefreshNetwork reads the subnet, the gateway, whether DHCP is likely, an address suggestion and
// the API candidates again for the network the container is going on.
func (s *Session) RefreshNetwork(ctx context.Context, bridge, vlan string) {
	s.Node.refreshNetwork(ctx, s.Facts, bridge, vlan)
}

func (n *Node) refreshNetwork(ctx context.Context, f *Facts, bridge, vlan string) {
	f.Prefix6, f.Gateway6 = netip.Prefix{}, ""
	f.Prefix, f.Gateway, f.GatewayFrom, f.NodeDHCP, f.SuggestedIP, f.Device, f.NodeHolds = netip.Prefix{}, "", "", false, "", "", false
	f.SuggestedCheck = AddrCheck{}
	if net, ok := f.network(bridge); ok && net.Kind == kindVNet {
		n.readVNet(ctx, f, bridge)
	} else {
		n.readHostNetwork(ctx, f, bridge, vlan)
	}
	if f.Prefix.IsValid() && f.Device != "" {
		f.SuggestedIP, f.SuggestedCheck = n.SuggestAddress(ctx, f.Device, f)
	}
	dev := f.Device
	if dev == "" {
		dev = bridge
	}
	f.Candidates = n.APICandidates(ctx, f, dev)
}

// readVNet takes the subnet and gateway of a VNet from the SDN's own configuration.
func (n *Node) readVNet(ctx context.Context, f *Facts, vnet string) {
	f.Prefix, f.Gateway = n.vnetSubnet(ctx, vnet, netip.Addr.Is4)
	if f.Gateway != "" {
		f.GatewayFrom = gwFromVNet
	}
	if !f.Prefix.IsValid() {
		f.Prefix6, f.Gateway6 = n.vnetSubnet(ctx, vnet, netip.Addr.Is6)
	}
	f.Device = vnet
}

// readHostNetwork takes the subnet, gateway and DHCP use of a network from the node's own address on it.
func (n *Node) readHostNetwork(ctx context.Context, f *Facts, bridge, vlan string) {
	f.Device, f.Prefix = n.networkDevice(ctx, bridge, vlan)
	f.NodeHolds = f.Prefix.IsValid()
	if !f.NodeHolds {
		n.readHostNetwork6(ctx, f, bridge, vlan)
		return
	}
	f.NodeDHCP = n.bridgeIsDHCP(f.Device)
	if gw := n.deviceGateway(ctx, "-4", f.Device); gw != "" {
		f.Gateway, f.GatewayFrom = gw, gwFromNode
	} else if g, err := netip.ParseAddr(f.RouteGateway); err == nil && f.Prefix.Contains(g) {
		f.Gateway, f.GatewayFrom = f.RouteGateway, gwFromNode
	}
}

// readHostNetwork6 takes the subnet and gateway of a bridge or VLAN device whose node address is
// only IPv6.
func (n *Node) readHostNetwork6(ctx context.Context, f *Facts, bridge, vlan string) {
	dev := bridge
	if vlan != "" {
		dev += "." + vlan
	}
	if p := n.bridgeAddress6(ctx, dev); p.IsValid() {
		f.Device, f.Prefix6, f.Gateway6 = dev, p.Masked(), n.deviceGateway(ctx, "-6", dev)
	}
}

// GuessGateway is the gateway for an address that is not in the network the gateway was found for:
// the node's gateway with its network part replaced by the address's and its host part kept. It is
// empty where no such gateway can be formed.
func GuessGateway(addr netip.Prefix, known string) string {
	g, err := netip.ParseAddr(known)
	if err != nil || !g.Is4() || !addr.IsValid() || !addr.Addr().Is4() {
		return ""
	}
	if addr.Contains(g) {
		return g.String()
	}
	mask := ^uint32(0) << (ipv4Bits - addr.Bits())
	gb, nb := g.As4(), addr.Masked().Addr().As4()
	v := binary.BigEndian.Uint32(nb[:]) | binary.BigEndian.Uint32(gb[:])&^mask
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], v)
	guess := netip.AddrFrom4(out)
	if guess == addr.Addr() || !usableHost(addr, guess) {
		return ""
	}
	return guess.String()
}

// usableHost reports whether a is a host address of the subnet, neither its network nor its IPv4
// broadcast address. A /31 and a /32 (IPv6: /127 and /128) have no such addresses.
func usableHost(p netip.Prefix, a netip.Addr) bool {
	if !p.Contains(a) {
		return false
	}
	if p.Bits() >= p.Addr().BitLen()-1 {
		return true
	}
	return a != p.Masked().Addr() && (!a.Is4() || a != lastAddress(p))
}

// ParseAddress4 reads an IPv4 address typed with or without a prefix. The prefix of known fills one
// in where none is typed. The second result is false when the text is no address, or has no prefix
// and none is known.
func ParseAddress4(text string, known netip.Prefix) (netip.Prefix, bool) {
	if !strings.Contains(text, "/") {
		if !IsIPv4(text) || !known.IsValid() {
			return netip.Prefix{}, false
		}
		text = fmt.Sprintf("%s/%d", text, known.Bits())
	}
	if !IsIPv4CIDR(text) {
		return netip.Prefix{}, false
	}
	p, err := netip.ParsePrefix(text)
	return p, err == nil
}

// checkPair checks the address and the gateway against each other: the address is a host of its
// subnet, is not the gateway, and the gateway lies in the subnet.
func checkPair(addr netip.Prefix, gateway string) error {
	if !usableHost(addr, addr.Addr()) {
		return fmt.Errorf("%s is the network or broadcast address of %s. Give a host address", addr.Addr(), addr.Masked())
	}
	g, err := netip.ParseAddr(gateway)
	if gateway == "" || err != nil {
		return nil //nolint:nilerr // an empty gateway is the caller's to judge, and a malformed one fails its own check.
	}
	switch {
	case g == addr.Addr():
		return fmt.Errorf("the address and the gateway are both %s", g)
	case !addr.Contains(g):
		return fmt.Errorf("gateway %s is outside %s", g, addr.Masked())
	case !usableHost(addr, g):
		return fmt.Errorf("gateway %s is the network or broadcast address of %s", g, addr.Masked())
	}
	return nil
}

// checkPair6 is checkPair for IPv6. A link-local gateway is allowed, a link-local address is not.
func checkPair6(addr netip.Prefix, gateway string) error {
	a := addr.Addr()
	if !a.IsGlobalUnicast() || a.IsLinkLocalUnicast() {
		return fmt.Errorf("%s is not a global address. Give one in the router's prefix", a)
	}
	g, err := netip.ParseAddr(gateway)
	if gateway == "" || err != nil || g.IsLinkLocalUnicast() {
		return nil //nolint:nilerr // an empty or link-local gateway needs no subnet check, and a malformed one fails its own check.
	}
	switch {
	case g == a:
		return fmt.Errorf("the address and the gateway are both %s", g)
	case !addr.Contains(g):
		return fmt.Errorf("gateway %s is outside %s", g, addr.Masked())
	}
	return nil
}

// OutsideSubnet is the message for an address outside the subnet the node knows of the network, empty
// when the subnet is unknown or holds the address.
func OutsideSubnet(known, addr netip.Prefix) string {
	if !known.IsValid() || known.Contains(addr.Addr()) {
		return ""
	}
	return fmt.Sprintf("%s is outside %s, the subnet of this network", addr.Addr(), known.Masked())
}
