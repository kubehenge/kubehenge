package installer

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// A container MTU above its bridge's MTU is refused, naming both. One at or below it, or on a
// bridge whose MTU cannot be read, passes.
func TestMTUAboveTheBridgeIsRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		link, mtu string
		refused   bool
	}{
		"above":      {"5: vmbr0: <UP> mtu 1500 qdisc noqueue\n", "9000", true},
		"equal":      {"5: vmbr0: <UP> mtu 9000 qdisc noqueue\n", "9000", false},
		"below":      {"5: vmbr0: <UP> mtu 1500 qdisc noqueue\n", "1400", false},
		"unreadable": {"", "9000", false},
		"none given": {"5: vmbr0: <UP> mtu 1500 qdisc noqueue\n", "", false},
	} {
		h := newHarness(t, opts{})
		h.exec.on("ip -o link show dev vmbr0", c.link)
		err := h.session(Config{MTU: c.mtu}).Prepare(context.Background())
		if c.refused != (err != nil) {
			t.Errorf("%s: refused=%v, got %v", name, c.refused, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "MTU 9000 is above the MTU 1500 of vmbr0") || !strings.Contains(err.Error(), "MTU of 1500 or less")) {
			t.Errorf("%s: the refusal lacks both values or a fix: %v", name, err)
		}
	}
}

// Proxmox VE carries a tag on a bridge that is not VLAN aware itself, by making a vmbrXvY bridge, so
// the installer accepts it either way.
func TestVLANOnABridgeThatIsNotVLANAware(t *testing.T) {
	t.Parallel()
	for _, aware := range []string{"0", "1"} {
		h := newHarness(t, opts{})
		h.exec.on("pvesh get /nodes/pve1/network", `[{"type":"bridge","iface":"vmbr0"}]`)
		h.exec.on("pvesh get /nodes/pve1/network/vmbr0", `{"iface":"vmbr0","type":"bridge","bridge_vlan_aware":`+aware+`}`)
		err := h.session(Config{Bridge: "vmbr0", VLAN: "100"}).Prepare(context.Background())
		if err != nil {
			t.Errorf("aware=%s: refused: %v", aware, err)
		}
	}
}

// An Open vSwitch bridge holds no address, its internal port does. The port is the device, so the
// subnet, the gateway and an address suggestion are read from it as for a Linux bridge.
func TestOpenVSwitchAddressOnAnInternalPort(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.on("pvesh get /nodes/pve1/network", `[{"type":"bridge","iface":"vmbr0"},{"type":"OVSBridge","iface":"vmbr8"},{"type":"OVSIntPort","iface":"ovsint","ovs_bridge":"vmbr8"}]`)
	h.exec.on("ip -4 -o addr show dev vmbr8", "")
	h.exec.on("ip -4 -o addr show dev ovsint", "9: ovsint    inet 10.96.0.1/24 scope global ovsint\n")
	h.exec.on("ip -4 route show default dev ovsint", "default via 10.96.0.254 dev ovsint\n")
	s := h.session(Config{Bridge: "vmbr8"})
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	f := s.Facts
	if f.Device != "ovsint" || f.Prefix.String() != "10.96.0.1/24" || f.Gateway != "10.96.0.254" || !f.NodeHolds {
		t.Errorf("device %q, prefix %v, gateway %q, holds %v", f.Device, f.Prefix, f.Gateway, f.NodeHolds)
	}
	if f.SuggestedIP == "" {
		t.Error("no address suggestion on the internal port's network")
	}
}

// unwrapNotices joins the continuation lines of wrapped notices, for tests that read a notice whole.
func unwrapNotices(s string) string {
	return strings.ReplaceAll(s, "\n           ", " ")
}

// Plain notices wrap at word boundaries to 80 columns and indent their continuation lines.
func TestPlainNoticesWrapAtWords(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	printNotice(&out, "the Proxmox VE API's certificate is signed by CN=Throwaway Lab CA, which signed this node's API certificate and is trusted")
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "kubehenge: the Proxmox") || !strings.HasPrefix(lines[1], "           ") {
		t.Fatalf("not wrapped and indented:\n%s", out.String())
	}
	for _, l := range lines {
		if len(l) > 80 {
			t.Errorf("line of %d columns: %q", len(l), l)
		}
	}
	if strings.Contains(out.String(), "Throw\n") || !strings.Contains(strings.Join(lines, " "), "CN=Throwaway Lab CA") {
		t.Errorf("a word was broken:\n%s", out.String())
	}
}

// The node's address on an Open vSwitch bridge commonly sits on a tagged internal port. The container
// goes on the bridge untagged, so that port's network is not its network, but with the same VLAN it is.
func TestOpenVSwitchTaggedInternalPortNeedsTheSameVLAN(t *testing.T) {
	t.Parallel()
	list := `[{"type":"OVSBridge","iface":"vmbr8"},{"type":"OVSIntPort","iface":"vlan20","ovs_bridge":"vmbr8","ovs_tag":20}]`
	for vlan, wantDev := range map[string]string{"": "vmbr8", "20": "vlan20"} {
		h := newHarness(t, opts{})
		h.exec.on("pvesh get /nodes/pve1/network", list)
		h.exec.on("pvesh get /nodes/pve1/network/vmbr8", `{"iface":"vmbr8","type":"OVSBridge"}`)
		h.exec.on("ip -4 -o addr show dev vmbr8", "")
		h.exec.on("ip -4 -o addr show dev vmbr8."+vlan, "")
		h.exec.on("ip -4 -o addr show dev vlan20", "9: vlan20    inet 10.20.0.1/24 scope global vlan20\n")
		h.exec.on("ip -4 route show default dev vlan20", "default via 10.20.0.254 dev vlan20\n")
		s := h.session(Config{Bridge: "vmbr8", VLAN: vlan})
		if err := s.Prepare(context.Background()); err != nil {
			t.Fatalf("vlan %q: %v", vlan, err)
		}
		if s.Facts.Device != wantDev || (vlan == "" && (s.Facts.Prefix.IsValid() || s.Facts.SuggestedIP != "")) {
			t.Errorf("vlan %q: device %q, prefix %v, suggestion %q", vlan, s.Facts.Device, s.Facts.Prefix, s.Facts.SuggestedIP)
		}
	}
}

// A default route on an Open vSwitch internal port is the port's bridge and tag, as vmbr0.20 is for a
// Linux bridge.
func TestOpenVSwitchDefaultRouteOnInternalPort(t *testing.T) {
	t.Parallel()
	for tag, want := range map[string]string{"20": "20", "": ""} {
		port := `{"type":"OVSIntPort","iface":"vlan20","ovs_bridge":"vmbr0"`
		if tag != "" {
			port += `,"ovs_tag":` + tag
		}
		h := newHarness(t, opts{})
		h.exec.on("pvesh get /nodes/pve1/network", `[{"type":"OVSBridge","iface":"vmbr0"},`+port+`}]`)
		h.exec.on("pvesh get /nodes/pve1/network/vmbr0", `{"iface":"vmbr0","type":"OVSBridge"}`)
		h.exec.on("ip -4 route show default", "default via 10.20.0.254 dev vlan20\n")
		h.exec.on("ip -4 -o addr show dev vmbr0", "")
		h.exec.on("ip -4 -o addr show dev vlan20", "9: vlan20    inet 10.20.0.1/24 scope global vlan20\n")
		h.exec.on("ip -4 route show default dev vlan20", "default via 10.20.0.254 dev vlan20\n")
		s := h.session(Config{})
		if err := s.Prepare(context.Background()); err != nil {
			t.Fatalf("tag %q: %v", tag, err)
		}
		f := s.Facts
		if f.DefaultBridge != "vmbr0" || f.DefaultVLAN != want || s.Cfg.VLAN != want || f.Device != "vlan20" ||
			f.Prefix.String() != "10.20.0.1/24" || f.Gateway != "10.20.0.254" {
			t.Errorf("tag %q: bridge %q, vlan %q/%q, device %q, prefix %v, gateway %q", tag, f.DefaultBridge, f.DefaultVLAN, s.Cfg.VLAN, f.Device, f.Prefix, f.Gateway)
		}
	}
}
