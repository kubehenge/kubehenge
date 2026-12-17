package provisioner

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	familyIPv4      = "IPv4"
	familyIPv6      = "IPv6"
	networkVariable = "network"
)

type nodeNetwork struct {
	Bridge     string         `json:"bridge"`
	VLAN       int            `json:"vlan"`
	IPFamilies []string       `json:"ipFamilies"`
	Gateway    string         `json:"gateway"`
	Prefix     int            `json:"prefix"`
	Addrs      []string       `json:"addresses"`
	IPv6       *familyNetwork `json:"ipv6"`
	DNSServers []string       `json:"dnsServers"`
	NTP        []string       `json:"ntp"`
	MTU        *int           `json:"mtu"`
	Queues     *int           `json:"queues"`
}

type familyNetwork struct {
	Addrs   []string `json:"addresses"`
	Prefix  int      `json:"prefix"`
	Gateway string   `json:"gateway"`
}

func (n *nodeNetwork) families() []string {
	if len(n.IPFamilies) == 0 {
		return []string{familyIPv4}
	}
	return n.IPFamilies
}

func (n *nodeNetwork) has(family string) bool {
	return slices.Contains(n.families(), family)
}

func (n *nodeNetwork) of(family string) *familyNetwork {
	if family == familyIPv6 {
		return n.IPv6
	}
	if n.Gateway == "" && n.Prefix == 0 && len(n.Addrs) == 0 {
		return nil
	}
	return &familyNetwork{Addrs: n.Addrs, Prefix: n.Prefix, Gateway: n.Gateway}
}

func familyPath(family string) string {
	if family == familyIPv6 {
		return "network.ipv6"
	}
	return networkVariable
}

func familyOf(a netip.Addr) string {
	if a.Unmap().Is4() {
		return familyIPv4
	}
	return familyIPv6
}

type nodeSubnet struct {
	family  string
	prefix  netip.Prefix
	gateway netip.Addr
}

func (n *nodeNetwork) subnets() ([]nodeSubnet, error) {
	out := make([]nodeSubnet, 0, len(n.families()))
	for _, family := range n.families() {
		f := n.of(family)
		path := familyPath(family)
		if f == nil {
			return nil, fmt.Errorf("%s: the cluster's families hold %s but the network has no %s settings", path, family, family)
		}
		gateway, err := netip.ParseAddr(f.Gateway)
		if err != nil || familyOf(gateway) != family {
			return nil, fmt.Errorf("%s.gateway: %q is no %s address", path, f.Gateway, family)
		}
		base := gateway
		if gateway.IsLinkLocalUnicast() {
			if len(f.Addrs) == 0 {
				return nil, fmt.Errorf("%s.gateway: %s is link-local and says nothing of the nodes' network. Give %s.addresses, a node address range", path, gateway, path)
			}
			span, serr := parseSpan(strings.TrimSpace(f.Addrs[0]))
			if serr != nil {
				return nil, fmt.Errorf("%s.addresses: %w", path, serr)
			}
			base = span.first
		}
		prefix, err := base.Prefix(f.Prefix)
		if err != nil {
			return nil, fmt.Errorf("%s.prefix: %w", path, err)
		}
		out = append(out, nodeSubnet{family: family, prefix: prefix, gateway: gateway})
	}
	return out, nil
}

func subnetOf(subnets []nodeSubnet, a netip.Addr) (nodeSubnet, bool) {
	i := slices.IndexFunc(subnets, func(s nodeSubnet) bool { return s.family == familyOf(a) })
	if i < 0 {
		return nodeSubnet{}, false
	}
	return subnets[i], true
}

func nodeSubnets(cluster *clusterv1.Cluster) ([]nodeSubnet, error) {
	network, err := variable[nodeNetwork](cluster, networkVariable)
	if err != nil {
		return nil, err
	}
	return network.subnets()
}

func clusterFamilies(cluster *clusterv1.Cluster) []string {
	network, _, err := optionalVariable[nodeNetwork](cluster, networkVariable)
	if err != nil {
		return []string{familyIPv4}
	}
	return network.families()
}

func lastAddress(p netip.Prefix) netip.Addr {
	first := p.Masked().Addr()
	b := first.AsSlice()
	for i := p.Bits(); i < first.BitLen(); i++ {
		b[i/byteBits] |= 1 << (byteBits - 1 - i%byteBits)
	}
	last, _ := netip.AddrFromSlice(b)
	return last
}

const byteBits = 8

func reservedAddresses(p netip.Prefix) []netip.Addr {
	if p.Addr().Is4() {
		if p.Bits() >= pointToPointBits {
			return nil
		}
		return []netip.Addr{p.Masked().Addr(), lastAddress(p)}
	}
	if p.Bits() >= pointToPointBitsIPv6 {
		return nil
	}
	return []netip.Addr{p.Masked().Addr()}
}

// RFC 6164: no subnet-router anycast address from this prefix length.
const pointToPointBitsIPv6 = 127

const maxCount = math.MaxInt32

func spanSize(s addressSpan) int {
	first, last := s.first.As16(), s.last.As16()
	hiF, hiL := binary.BigEndian.Uint64(first[:8]), binary.BigEndian.Uint64(last[:8])
	loF, loL := binary.BigEndian.Uint64(first[8:]), binary.BigEndian.Uint64(last[8:])
	if hiL != hiF {
		return maxCount
	}
	n := loL - loF
	if n >= maxCount {
		return maxCount
	}
	return int(n) + 1
}

func validateFamilies(old, c *clusterv1.Cluster) field.ErrorList {
	path := field.NewPath("spec", "topology", "variables").Key(networkVariable)
	network, set, err := optionalVariable[nodeNetwork](c, networkVariable)
	if err != nil || !set {
		return nil
	}
	var errs field.ErrorList
	if old == nil || variableChanged(old, c, networkVariable) {
		for _, p := range familiesProblems(&network) {
			errs = append(errs, field.Invalid(path, nil, p))
		}
	}
	if old != nil {
		if was, _, err := optionalVariable[nodeNetwork](old, networkVariable); err == nil {
			errs = append(errs, fixedNetwork(&was, &network, path)...)
		}
	}
	return errs
}

const networkFixed = ", since the cluster's API address and the pods' ranges were made for this network"

func fixedNetwork(was, now *nodeNetwork, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	if !slices.Equal(was.families(), now.families()) {
		errs = append(errs, field.Forbidden(path.Child("ipFamilies"), "the address families are chosen when the cluster is created"+networkFixed))
	}
	if was.Bridge != now.Bridge {
		errs = append(errs, field.Forbidden(path.Child("bridge"), "the bridge is chosen when the cluster is created"+networkFixed))
	}
	if was.VLAN != now.VLAN {
		errs = append(errs, field.Forbidden(path.Child("vlan"), "the VLAN is chosen when the cluster is created"+networkFixed))
	}
	return errs
}

func cniOf(c *clusterv1.Cluster, class *clusterv1.ClusterClass) string {
	cni, set, err := optionalVariable[string](c, "cni")
	if err != nil {
		return ""
	}
	if set {
		return cni
	}
	i := slices.IndexFunc(class.Spec.Variables, func(v clusterv1.ClusterClassVariable) bool { return v.Name == "cni" })
	if i < 0 || class.Spec.Variables[i].Schema.OpenAPIV3Schema.Default == nil ||
		json.Unmarshal(class.Spec.Variables[i].Schema.OpenAPIV3Schema.Default.Raw, &cni) != nil {
		return ""
	}
	return cni
}

func familiesProblems(n *nodeNetwork) []string {
	return append(addressFamilyProblems(n), dnsFamilyProblems(n)...)
}

func addressFamilyProblems(n *nodeNetwork) []string {
	var problems []string
	for _, family := range []string{familyIPv4, familyIPv6} {
		f := n.of(family)
		if f == nil {
			continue
		}
		path := familyPath(family)
		for _, e := range f.Addrs {
			s, err := parseSpan(strings.TrimSpace(e))
			if err == nil && familyOf(s.first) != family {
				problems = append(problems, fmt.Sprintf("%s.addresses holds %s addresses, and %s is %s", path, family, e, familyOf(s.first)))
			}
		}
	}
	return problems
}

func dnsFamilyProblems(n *nodeNetwork) []string {
	var problems []string
	seen := map[string]bool{}
	for _, d := range n.DNSServers {
		a, err := netip.ParseAddr(strings.TrimSpace(d))
		if err != nil {
			problems = append(problems, fmt.Sprintf("DNS server %q is no IP address", d))
			continue
		}
		if !n.has(familyOf(a)) {
			problems = append(problems, fmt.Sprintf("DNS server %s is %s, which the cluster's nodes do not have", a, familyOf(a)))
		}
		seen[familyOf(a)] = true
	}
	if len(n.families()) == 2 && len(n.DNSServers) > 0 {
		for _, family := range n.families() {
			if !seen[family] {
				problems = append(problems, "a dual-stack cluster needs a DNS server of each family, and none is "+family)
			}
		}
	}
	return problems
}
