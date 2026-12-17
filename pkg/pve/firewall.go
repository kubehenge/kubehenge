package pve

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// APIReach exists since, with the datacenter firewall on, each node's firewall accepts port 8006 only from its local network
// and the IPSet management (PVE::Firewall::local_network, proxmox-ve-config HostConfig::management_ips).
type APIReach struct {
	Enabled      bool
	LocalNetwork string
	Management   []IPSetEntry
	Aliases      map[string]string
	Nodes        []NodeReach
	Unread       []string
}

type IPSetEntry struct {
	CIDR    string
	NoMatch bool
}

type NodeReach struct {
	Node       string
	Address    netip.Addr
	Interfaces []netip.Prefix
}

type Reach struct {
	Cut    []netip.Addr
	Unsure []string
}

func (a *Accounts) APIReach(ctx context.Context, t *Ticket) (*APIReach, error) {
	return ReadAPIReach(ctx, func(ctx context.Context, path string, out any) error { return a.get(ctx, t, path, out) })
}

func ReadAPIReach(ctx context.Context, get Getter) (*APIReach, error) {
	var options struct {
		Enable flag `json:"enable"`
	}
	if err := get(ctx, "/cluster/firewall/options", &options); err != nil {
		return nil, fmt.Errorf("reading the datacenter firewall's options: %w", err)
	}
	r := &APIReach{Enabled: bool(options.Enable), Aliases: map[string]string{}}

	var aliases []struct {
		Name string `json:"name"`
		CIDR string `json:"cidr"`
	}
	if err := get(ctx, "/cluster/firewall/aliases", &aliases); err != nil {
		r.Unread = append(r.Unread, "the datacenter firewall's aliases")
	}
	for _, a := range aliases {
		r.Aliases[a.Name] = a.CIDR
	}
	r.LocalNetwork = r.Aliases["local_network"]

	var entries []struct {
		CIDR    string `json:"cidr"`
		NoMatch flag   `json:"nomatch"`
	}
	// Reading an IPSet that does not exist is an error.
	var sets []struct {
		Name string `json:"name"`
	}
	hasManagement := false
	if err := get(ctx, "/cluster/firewall/ipset", &sets); err != nil {
		r.Unread = append(r.Unread, "the datacenter firewall's IPSets")
	}
	for _, s := range sets {
		hasManagement = hasManagement || s.Name == "management"
	}
	if hasManagement {
		if err := get(ctx, "/cluster/firewall/ipset/management", &entries); err != nil {
			r.Unread = append(r.Unread, "the IPSet management")
		}
	}
	for _, e := range entries {
		r.Management = append(r.Management, IPSetEntry{CIDR: e.CIDR, NoMatch: bool(e.NoMatch)})
	}

	readNodes(ctx, r, get)
	return r, nil
}

func readNodes(ctx context.Context, r *APIReach, get Getter) {
	var status []struct {
		Type string `json:"type"`
		Name string `json:"name"`
		IP   string `json:"ip"`
	}
	var nodes []struct {
		Node string `json:"node"`
	}
	if err := get(ctx, "/nodes", &nodes); err != nil {
		r.Unread = append(r.Unread, "the list of nodes")
		return
	}
	if err := get(ctx, "/cluster/status", &status); err != nil {
		r.Unread = append(r.Unread, "the nodes' addresses")
	}
	addresses := map[string]netip.Addr{}
	for _, s := range status {
		if ip, err := netip.ParseAddr(s.IP); s.Type == nodeType && err == nil {
			addresses[s.Name] = ip
		}
	}
	for _, n := range nodes {
		if reach, on := readNode(ctx, r, get, n.Node, addresses[n.Node]); on {
			r.Nodes = append(r.Nodes, reach)
		}
	}
}

func readNode(ctx context.Context, r *APIReach, get Getter, name string, address netip.Addr) (NodeReach, bool) {
	escaped := url.PathEscape(name)
	var options struct {
		Enable *flag `json:"enable"`
	}
	// A node without the option has its firewall on.
	if err := get(ctx, "/nodes/"+escaped+"/firewall/options", &options); err == nil && options.Enable != nil && !*options.Enable {
		return NodeReach{}, false
	}
	reach := NodeReach{Node: name, Address: address}
	var ifaces []struct {
		CIDR  string `json:"cidr"`
		CIDR6 string `json:"cidr6"`
	}
	if err := get(ctx, "/nodes/"+escaped+"/network", &ifaces); err != nil {
		r.Unread = append(r.Unread, "the interfaces of node "+name)
	}
	for _, i := range ifaces {
		for _, text := range [...]string{i.CIDR, i.CIDR6} {
			if p, err := netip.ParsePrefix(text); err == nil {
				reach.Interfaces = append(reach.Interfaces, p.Masked())
			}
		}
	}
	return reach, true
}

func (r *APIReach) Cut(addrs []netip.Addr) Reach {
	var out Reach
	unsure := map[string]bool{}
	for _, a := range addrs {
		in, unresolved := r.inManagement(a)
		if in {
			continue
		}
		cut, allLocal := r.nodesLocal(a, unsure)
		if allLocal {
			continue
		}
		if cut {
			out.Cut = append(out.Cut, a)
		}
		for _, name := range r.Unread {
			unsure[name] = true
		}
		if unresolved != "" {
			unsure[unresolved] = true
		}
	}
	out.Unsure = slices.Sorted(func(yield func(string) bool) {
		for k := range unsure {
			if !yield(k) {
				return
			}
		}
	})
	return out
}

func (r *APIReach) Judges(endpoints []netip.Addr, port string) bool {
	return port == APIPort && slices.ContainsFunc(r.Nodes, func(n NodeReach) bool { return slices.Contains(endpoints, n.Address) })
}

func (r *APIReach) nodesLocal(a netip.Addr, unsure map[string]bool) (bool, bool) {
	cut, allLocal := false, true
	for i := range r.Nodes {
		n := &r.Nodes[i]
		local, known := r.local(n, a)
		switch {
		case local:
		case known:
			cut, allLocal = true, false
		default:
			allLocal = false
			unsure["the local network of node "+n.Node] = true
		}
	}
	return cut, allLocal
}

func (r *APIReach) local(n *NodeReach, a netip.Addr) (bool, bool) {
	if r.LocalNetwork != "" {
		p, ok := parseSource(r.LocalNetwork)
		return ok && p.Contains(a), ok
	}
	if !n.Address.IsValid() {
		return false, false
	}
	found := false
	for _, p := range n.Interfaces {
		if p.Contains(n.Address) {
			found = true
			if p.Contains(a) {
				return true, true
			}
		}
	}
	if !found {
		return false, false
	}
	if n.Address.Is4() != a.Is4() {
		return slices.ContainsFunc(n.Interfaces, func(p netip.Prefix) bool { return p.Contains(a) }), true
	}
	return false, true
}

func (r *APIReach) inManagement(a netip.Addr) (bool, string) {
	matched, excluded, unresolved := false, false, ""
	for _, e := range r.Management {
		p, ok := parseSource(e.CIDR)
		if !ok {
			name := strings.TrimPrefix(e.CIDR, "dc/")
			if p, ok = parseSource(r.Aliases[name]); !ok {
				unresolved = "the IPSet management entry " + e.CIDR
				continue
			}
		}
		switch {
		case !p.Contains(a):
		case e.NoMatch:
			excluded = true
		default:
			matched = true
		}
	}
	in := matched && !excluded
	if in || excluded {
		unresolved = ""
	}
	return in, unresolved
}

func parseSource(text string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(strings.TrimSpace(text)); err == nil {
		return p.Masked(), true
	}
	if a, err := netip.ParseAddr(strings.TrimSpace(text)); err == nil {
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	return netip.Prefix{}, false
}

func SourcePrefixes(source string) ([]netip.Prefix, error) {
	if first, last, isRange := strings.Cut(source, "-"); isRange {
		from, fromErr := netip.ParseAddr(strings.TrimSpace(first))
		to, toErr := netip.ParseAddr(strings.TrimSpace(last))
		if fromErr != nil || toErr != nil || from.BitLen() != to.BitLen() || to.Less(from) {
			return nil, fmt.Errorf("invalid firewall source %q: not an address range", source)
		}
		return rangePrefixes(from.WithZone(""), to.WithZone("")), nil
	}
	if strings.Contains(source, "/") {
		prefix, err := netip.ParsePrefix(source)
		if err != nil {
			return nil, fmt.Errorf("invalid firewall source %q: %w", source, err)
		}
		return []netip.Prefix{prefix.Masked()}, nil
	}
	addr, err := netip.ParseAddr(source)
	if err != nil {
		return nil, fmt.Errorf("invalid firewall source %q: %w", source, err)
	}
	addr = addr.WithZone("")
	return []netip.Prefix{netip.PrefixFrom(addr, addr.BitLen())}, nil
}

func rangePrefixes(from, to netip.Addr) []netip.Prefix {
	var prefixes []netip.Prefix
	for {
		bits := from.BitLen()
		for bits > 0 {
			wider := netip.PrefixFrom(from, bits-1).Masked()
			if wider.Addr() != from || lastAddr(wider).Compare(to) > 0 {
				break
			}
			bits--
		}
		prefix := netip.PrefixFrom(from, bits)
		prefixes = append(prefixes, prefix)
		last := lastAddr(prefix)
		if last.Compare(to) >= 0 {
			return prefixes
		}
		from = last.Next()
	}
}

const bitsPerByte = 8

func lastAddr(prefix netip.Prefix) netip.Addr {
	b := prefix.Addr().AsSlice()
	for i := prefix.Bits(); i < len(b)*bitsPerByte; i++ {
		b[i/bitsPerByte] |= 1 << (bitsPerByte - 1 - i%bitsPerByte)
	}
	addr, _ := netip.AddrFromSlice(b)
	return addr
}

func EndpointAddresses(ctx context.Context, endpoint string) ([]netip.Addr, string) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return nil, ""
	}
	port := u.Port()
	if port == "" {
		port = "8006"
	}
	if ip, perr := netip.ParseAddr(u.Hostname()); perr == nil {
		return []netip.Addr{ip.Unmap()}, port
	}
	resolved, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil {
		return nil, port
	}
	out := make([]netip.Addr, len(resolved))
	for i, ip := range resolved {
		out[i] = ip.Unmap()
	}
	return out, port
}

const APIPort = "8006"

const UnjudgedMessage = "Could not tell whether the Proxmox VE nodes' firewall lets the management side in, as the API is not reached at a node's address on port 8006. Check that the appliance and the management cluster's nodes are in the datacenter firewall's IPSet management."

func LockoutMessage(cut []netip.Addr) string {
	if len(cut) == 0 {
		return ""
	}
	texts := make([]string, len(cut))
	for i, a := range cut {
		texts[i] = a.String()
	}
	list := strings.Join(texts, ", ")
	return fmt.Sprintf("The Proxmox VE nodes' firewall lets the API in only from each node's local network and the IPSet management, so it would cut off %s. Add %s to the datacenter firewall's IPSet management.", list, list)
}

func UnsureMessage(unsure []string) string {
	if len(unsure) == 0 {
		return ""
	}
	return fmt.Sprintf("Could not tell whether the Proxmox VE nodes' firewall lets the rest of the management side in, for want of %s. Check that its addresses are in the datacenter firewall's IPSet management.", strings.Join(unsure, ", "))
}
