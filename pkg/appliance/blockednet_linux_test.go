//go:build linux

package appliance

import (
	"net/netip"
	"testing"
)

func TestNeighbourIn(t *testing.T) {
	t.Parallel()
	const table = `IP address       HW type     Flags       HW address            Mask     Device
10.0.0.11        0x1         0x0         00:00:00:00:00:00     *        eth0
10.0.0.12        0x1         0x2         bc:24:11:aa:bb:cc     *        eth0
`
	for address, want := range map[string]neighbour{"10.0.0.11": neighbourSilent, "10.0.0.12": neighbourAnswered, "10.0.0.13": neighbourUnknown} {
		if got := neighbourIn(table, netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: got %d, want %d", address, got, want)
		}
	}
}

func TestMACIn(t *testing.T) {
	t.Parallel()
	const table = `IP address       HW type     Flags       HW address            Mask     Device
10.0.0.11        0x1         0x0         00:00:00:00:00:00     *        eth0
10.0.0.12        0x1         0x2         BC:24:11:AA:BB:CC     *        eth0
`
	for address, want := range map[string]string{"10.0.0.11": "", "10.0.0.12": "bc:24:11:aa:bb:cc", "10.0.0.13": ""} {
		if got := macIn(table, netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: got %q, want %q", address, got, want)
		}
	}
}
