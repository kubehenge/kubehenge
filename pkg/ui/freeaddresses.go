package ui

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	freeStart        = 20
	probeMost        = 256
	probeWindow      = 32
	checkMost        = 64
	nodesMost        = 64
	pointToPoint     = 31
	pointToPointIPv6 = 127
	smallHostBits    = 7
	byteBits         = 8
)

const (
	familyNameIPv4 = "IPv4"
	familyNameIPv6 = "IPv6"
)

type freeRequest struct {
	VLAN     int      `json:"vlan"`
	Nodes    int      `json:"nodes"`
	Check    []string `json:"check"`
	Families []string `json:"families"`
	Gateway  string   `json:"gateway,omitempty"`
	Prefix   int      `json:"prefix,omitempty"`
	Gateway6 string   `json:"gateway6,omitempty"`
	Prefix6  int      `json:"prefix6,omitempty"`
}

type freeView struct {
	Network    string   `json:"network,omitempty"`
	Endpoint   string   `json:"endpoint,omitempty"`
	Addresses  string   `json:"addresses,omitempty"`
	Full       bool     `json:"full,omitempty"`
	Network6   string   `json:"network6,omitempty"`
	Endpoint6  string   `json:"endpoint6,omitempty"`
	Addresses6 string   `json:"addresses6,omitempty"`
	Full6      bool     `json:"full6,omitempty"`
	Answering  []string `json:"answering"`
}

type bridgeFamily struct {
	network  netip.Prefix
	reserved [][2]netip.Addr
}

func wantedFamilies(names []string) (bool, bool, error) {
	if len(names) == 0 {
		return true, false, nil
	}
	var want4, want6 bool
	for _, n := range names {
		switch n {
		case familyNameIPv4:
			want4 = true
		case familyNameIPv6:
			want6 = true
		default:
			return false, false, fmt.Errorf("families: %q is neither %s nor %s", n, familyNameIPv4, familyNameIPv6)
		}
	}
	return want4, want6, nil
}

func (s *Server) freeAddresses(w http.ResponseWriter, r *http.Request, u user) {
	var req freeRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.Nodes < 0 || req.Nodes > nodesMost {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("nodes: 0 to %d", nodesMost))
		return
	}
	if _, _, err := wantedFamilies(req.Families); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	may, err := s.placesClusters(ctx, u)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	if !may {
		writeError(w, http.StatusForbidden, fmt.Sprintf("%s needs %s on %s", u.ticket.Username, privChange, s.workloadPoolPath()))
		return
	}
	bridge := r.PathValue("bridge")
	view := freeView{Answering: []string{}}
	v4, v6, err := s.bridgeNetworks(ctx, u, r.PathValue("node"), bridge)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	v4, v6 = req.searched(v4, v6)
	if (!v4.network.IsValid() && !v6.network.IsValid()) || req.VLAN != 0 {
		writeJSON(w, http.StatusOK, view)
		return
	}
	taken, err := s.takenAddresses(ctx, bridge, req.VLAN)
	if err != nil {
		s.Log.Error("reading the clusters' addresses", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read the other clusters' addresses")
		return
	}
	known := s.knownHosts(ctx, u)
	taken = append(taken, known...)
	var check []netip.Addr
	for _, f := range []bridgeFamily{v4, v6} {
		if f.network.IsValid() {
			check = append(check, checked(req.Check, f.network)...)
		}
	}
	answering := s.answering(ctx, check, known)
	for _, a := range slices.SortedFunc(maps.Keys(answering), netip.Addr.Compare) {
		view.Answering = append(view.Answering, a.String())
	}
	if v4.network.IsValid() {
		view.Network = v4.network.String()
		view.Endpoint, view.Addresses = s.suggest(ctx, v4, taken, req.Nodes)
		view.Full = req.Nodes > 0 && view.Addresses == ""
	}
	if v6.network.IsValid() {
		view.Network6 = v6.network.String()
		view.Endpoint6, view.Addresses6 = s.suggest(ctx, v6, taken, req.Nodes)
		view.Full6 = req.Nodes > 0 && view.Addresses6 == ""
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) answering(ctx context.Context, check []netip.Addr, known [][2]netip.Addr) map[netip.Addr]bool {
	answering := map[netip.Addr]bool{}
	var probe []netip.Addr
	for _, a := range check {
		if slices.ContainsFunc(known, func(k [2]netip.Addr) bool { return k[0].Compare(a) <= 0 && a.Compare(k[1]) <= 0 }) {
			answering[a] = true
		} else {
			probe = append(probe, a)
		}
	}
	for a := range s.probe(ctx, probe) {
		answering[a] = true
	}
	return answering
}

func (s *Server) suggest(ctx context.Context, f bridgeFamily, taken [][2]netip.Addr, nodes int) (string, string) {
	if nodes == 0 {
		return "", ""
	}
	run := s.freeRun(ctx, f.network, append(slices.Clone(taken), f.reserved...), nodes+1)
	if run == nil {
		return "", ""
	}
	addresses := run[1].String()
	if last := run[len(run)-1]; last != run[1] {
		addresses += "-" + last.String()
	}
	return run[0].String(), addresses
}

func (s *Server) bridgeNetworks(ctx context.Context, u user, node, bridge string) (bridgeFamily, bridgeFamily, error) {
	p := s.at(ctx, u)
	bridges, err := p.accounts.Bridges(ctx, p.ticket, node)
	if err != nil {
		return bridgeFamily{}, bridgeFamily{}, fmt.Errorf("reading the bridges of %s: %w", node, err)
	}
	var v4, v6 bridgeFamily
	for i := range bridges {
		b := &bridges[i]
		if b.Bridge != bridge {
			continue
		}
		if f, ok := familyOn(b.CIDR, b.Gateway, true); ok && !v4.network.IsValid() {
			v4 = f
		}
		if f, ok := familyOn(b.CIDR6, b.Gateway6, false); ok && !v6.network.IsValid() {
			v6 = f
		}
	}
	return v4, v6, nil
}

func familyOn(cidr, gateway string, is4 bool) (bridgeFamily, bool) {
	own, ok := ownAddress(cidr, is4)
	if !ok {
		return bridgeFamily{}, false
	}
	reserved := [][2]netip.Addr{{own.Addr(), own.Addr()}}
	if gw, err := netip.ParseAddr(gateway); err == nil {
		reserved = append(reserved, [2]netip.Addr{gw, gw})
	}
	return bridgeFamily{network: own.Masked(), reserved: reserved}, true
}

func (req *freeRequest) searched(bridge4, bridge6 bridgeFamily) (bridgeFamily, bridgeFamily) {
	want4, want6, _ := wantedFamilies(req.Families)
	var v4, v6 bridgeFamily
	if want4 {
		v4 = searchedIn(bridge4, familyNameIPv4, req.Gateway, req.Prefix)
	}
	if want6 {
		v6 = searchedIn(bridge6, familyNameIPv6, req.Gateway6, req.Prefix6)
	}
	return v4, v6
}

func searchedIn(bridge bridgeFamily, family, gateway string, prefix int) bridgeFamily {
	if gateway == "" {
		return bridge
	}
	gw, err := netip.ParseAddr(gateway)
	if err != nil || gw.Zone() != "" || gw.Is4In6() || gw.Is4() != (family == familyNameIPv4) {
		return bridgeFamily{}
	}
	if gw.Is6() && gw.IsLinkLocalUnicast() {
		return bridge
	}
	network, err := gw.Prefix(prefix)
	if err != nil || prefix < 1 {
		return bridgeFamily{}
	}
	return bridgeFamily{network: network, reserved: append(slices.Clone(bridge.reserved), [2]netip.Addr{gw, gw})}
}

func (s *Server) knownHosts(ctx context.Context, u user) [][2]netip.Addr {
	var known []netip.Addr
	p := s.at(ctx, u)
	if reported, err := p.accounts.NodeAddresses(ctx, p.ticket); err == nil {
		for _, text := range reported {
			if ip, err := netip.ParseAddr(text); err == nil {
				known = append(known, ip)
			}
		}
	}
	if s.Appliance != nil {
		if saved := s.Appliance.SavedSettings(); saved != nil {
			known = append(known, setupAddresses(saved)...)
		}
		for _, text := range s.Appliance.OwnAddresses() {
			if ip, err := netip.ParseAddr(text); err == nil {
				known = append(known, ip)
			}
		}
	}
	out := make([][2]netip.Addr, 0, len(known))
	for _, a := range known {
		out = append(out, [2]netip.Addr{a, a})
	}
	return out
}

func ownAddress(cidr string, is4 bool) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(cidr)
	return p, err == nil && p.Addr().Is4() == is4 && !p.Addr().Is4In6()
}

func (s *Server) takenAddresses(ctx context.Context, bridge string, vlan int) ([][2]netip.Addr, error) {
	kube := s.currentKube()
	if kube == nil {
		return nil, nil
	}
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	return provisioner.TakenAddresses(list.Items, bridge, vlan), nil
}

func (s *Server) freeRun(ctx context.Context, network netip.Prefix, taken [][2]netip.Addr, n int) []netip.Addr {
	first, last := hosts(network)
	start := first
	if network.Addr().BitLen()-network.Bits() >= smallHostBits {
		start = advance(network.Addr(), freeStart)
	}
	var candidates []netip.Addr
	for a := start; a.IsValid() && a.Compare(last) <= 0 && len(candidates) < probeMost; a = a.Next() {
		if !slices.ContainsFunc(taken, func(t [2]netip.Addr) bool { return t[0].Compare(a) <= 0 && a.Compare(t[1]) <= 0 }) {
			candidates = append(candidates, a)
		}
	}
	var run []netip.Addr
	for window := range slices.Chunk(candidates, probeWindow) {
		answering := s.probe(ctx, window)
		for _, a := range window {
			if answering[a] || (len(run) > 0 && run[len(run)-1].Next() != a) {
				run = run[:0]
			}
			if answering[a] {
				continue
			}
			run = append(run, a)
			if len(run) == n {
				return run
			}
		}
	}
	return nil
}

func checked(entries []string, network netip.Prefix) []netip.Addr {
	first, last := hosts(network)
	var out []netip.Addr
	for _, e := range entries {
		spans, err := provisioner.AddressSpans([]string{e})
		if err != nil {
			continue
		}
		from, to := spans[0][0], spans[0][1]
		if from.Less(first) {
			from = first
		}
		if last.Less(to) {
			to = last
		}
		for a := from; a.IsValid() && a.Compare(to) <= 0; a = a.Next() {
			if len(out) == checkMost {
				return out
			}
			out = append(out, a)
		}
	}
	return out
}

func hosts(network netip.Prefix) (netip.Addr, netip.Addr) {
	first, last := network.Addr(), lastAddr(network)
	switch {
	case network.Addr().Is4() && network.Bits() < pointToPoint:
		return first.Next(), last.Prev()
	case network.Addr().Is6() && network.Bits() < pointToPointIPv6:
		return first.Next(), last
	}
	return first, last
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*byteBits; i++ {
		b[i/byteBits] |= 1 << (byteBits - 1 - i%byteBits)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

func advance(a netip.Addr, n int) netip.Addr {
	for ; n > 0 && a.IsValid(); n-- {
		a = a.Next()
	}
	return a
}

func (s *Server) probe(ctx context.Context, addrs []netip.Addr) map[netip.Addr]bool {
	if len(addrs) == 0 {
		return nil
	}
	if s.Probe != nil {
		return s.Probe(ctx, addrs)
	}
	return probeAddresses(ctx, addrs, s.Log)
}
