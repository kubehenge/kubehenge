package installer

import (
	"context"
	"net/netip"
	"testing"
)

func vnetSession(t *testing.T, subnets string) *Session {
	t.Helper()
	h := newHarness(t, opts{})
	h.exec.on("pvesh get /cluster/sdn/vnets", `[{"vnet":"vn1","zone":"z1"}]`)
	h.exec.on("pvesh get /cluster/sdn/vnets/vn1/subnets", subnets)
	s := h.session(Config{Bridge: "vn1"})
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

// A VNet whose only subnet is IPv6 offers that subnet and its gateway, and no IPv4 one.
func TestIPv6OnlyVNetOffersItsSubnetAndGateway(t *testing.T) {
	t.Parallel()
	s := vnetSession(t, `[{"cidr":"2001:db8:1::/64","gateway":"2001:db8:1::1"}]`)
	f := s.Facts
	if f.Prefix6.String() != "2001:db8:1::/64" || f.Gateway6 != "2001:db8:1::1" || f.Prefix.IsValid() || f.Gateway != "" {
		t.Errorf("prefix6 %v gateway6 %q, prefix %v gateway %q", f.Prefix6, f.Gateway6, f.Prefix, f.Gateway)
	}
	if n, _ := f.network("vn1"); n.Subnet.String() != "2001:db8:1::/64" {
		t.Errorf("listed subnet %v", n.Subnet)
	}
}

// A VNet with both families keeps the IPv4 subnet first and reads no IPv6 one.
func TestVNetWithBothFamiliesOffersIPv4(t *testing.T) {
	t.Parallel()
	s := vnetSession(t, `[{"cidr":"2001:db8:1::/64","gateway":"2001:db8:1::1"},{"cidr":"192.0.2.0/24","gateway":"192.0.2.1"}]`)
	f := s.Facts
	if f.Prefix.String() != "192.0.2.0/24" || f.Gateway != "192.0.2.1" || f.Prefix6.IsValid() || f.Gateway6 != "" {
		t.Errorf("prefix %v gateway %q, prefix6 %v gateway6 %q", f.Prefix, f.Gateway, f.Prefix6, f.Gateway6)
	}
	if n, _ := f.network("vn1"); n.Subnet.String() != "192.0.2.0/24" {
		t.Errorf("listed subnet %v", n.Subnet)
	}
}

// A bridge whose node address is only IPv6 offers its subnet and the gateway of the node's route.
func TestIPv6OnlyBridgeOffersItsSubnetAndGateway(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.on("pvesh get /nodes/pve1/network", `[{"type":"bridge","iface":"vmbr6"}]`)
	h.exec.on("ip -4 -o addr show dev vmbr6", "")
	h.exec.on("ip -6 -o addr show dev vmbr6", "5: vmbr6    inet6 2001:db8:2::10/64 scope global \n")
	h.exec.on("ip -6 route show default dev vmbr6", "default via fe80::1 dev vmbr6 proto ra metric 1024\n")
	s := h.session(Config{Bridge: "vmbr6"})
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	f := s.Facts
	if f.Device != "vmbr6" || f.Prefix6.String() != "2001:db8:2::/64" || f.Gateway6 != "fe80::1" || f.Prefix.IsValid() {
		t.Errorf("device %q, prefix6 %v, gateway6 %q, prefix %v", f.Device, f.Prefix6, f.Gateway6, f.Prefix)
	}
	if n, _ := f.network("vmbr6"); n.Subnet.String() != "2001:db8:2::/64" {
		t.Errorf("listed subnet %v", n.Subnet)
	}
}

// The address helpers take an IPv6 prefix without panicking.
func TestAddressHelpersTakeIPv6(t *testing.T) {
	t.Parallel()
	p := netip.MustParsePrefix("2001:db8::10/64")
	if got := lastAddress(p).String(); got != "2001:db8::ffff:ffff:ffff:ffff" {
		t.Errorf("lastAddress %s", got)
	}
	if got := lastAddress(netip.MustParsePrefix("192.0.2.9/24")).String(); got != "192.0.2.255" {
		t.Errorf("lastAddress v4 %s", got)
	}
	for a, want := range map[string]bool{"2001:db8::10": true, "2001:db8::": false, "2001:db8::ffff:ffff:ffff:ffff": true, "2001:db9::1": false} {
		if got := usableHost(p, netip.MustParseAddr(a)); got != want {
			t.Errorf("usableHost %s = %v", a, got)
		}
	}
	if got := GuessGateway(p, "192.0.2.1"); got != "" {
		t.Errorf("GuessGateway %q", got)
	}
	if got := GuessGateway(p, "2001:db8::1"); got != "" {
		t.Errorf("GuessGateway v6 %q", got)
	}
}
