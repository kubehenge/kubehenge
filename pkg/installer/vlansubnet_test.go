package installer

import (
	"context"
	"testing"
)

// A VLAN-aware bridge with no address of its own, whose node address sits on a VLAN device
// (vmbr1.20), is listed with that device's subnet.
func TestBridgeListShowsTheVLANDevicesSubnet(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.on("pvesh get /nodes/pve1/network", `[{"type":"bridge","iface":"vmbr0"},{"type":"bridge","iface":"vmbr1"},{"type":"vlan","iface":"vmbr1.20"},{"type":"vlan","iface":"eno1.30"}]`)
	h.exec.on("ip -4 -o addr show dev vmbr1", "")
	h.exec.on("ip -4 -o addr show dev vmbr1.20", "7: vmbr1.20    inet 198.51.100.10/24 scope global vmbr1.20\n")
	got := map[string]string{}
	for _, n := range h.node.networks(context.Background()) {
		got[n.Name] = n.Subnet.String()
	}
	if got["vmbr1"] != "198.51.100.0/24" {
		t.Errorf("vmbr1 has subnet %q", got["vmbr1"])
	}
	if got["vmbr0"] == "198.51.100.0/24" {
		t.Errorf("vmbr0 took another bridge's VLAN subnet: %q", got["vmbr0"])
	}
}
