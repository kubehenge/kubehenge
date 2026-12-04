//go:build linux

package appliance

import (
	"net"
	"net/netip"
	"os"
	"strings"
)

// systemNeighbour reads the kernel's neighbour entry for an IPv4 address on one of the appliance's own
// networks, as the connection attempt left it.
func systemNeighbour(address netip.Addr) neighbour {
	if !address.Is4() || !onLink(address) {
		return neighbourUnknown
	}
	table, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return neighbourUnknown
	}
	return neighbourIn(string(table), address)
}

// NeighbourMAC is the MAC address the kernel's neighbour table holds for an IPv4 address on one of
// the appliance's own networks, or empty when it has none.
func NeighbourMAC(address netip.Addr) string {
	if !address.Is4() || !onLink(address) {
		return ""
	}
	table, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return ""
	}
	return macIn(string(table), address)
}

// macIn finds the hardware address of an answered entry in the text of /proc/net/arp.
func macIn(table string, address netip.Addr) string {
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[0] == address.String() && fields[2] != "0x0" {
			return strings.ToLower(fields[3])
		}
	}
	return ""
}

// neighbourIn finds address in the text of /proc/net/arp.
func neighbourIn(table string, address netip.Addr) neighbour {
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != address.String() {
			continue
		}
		// INCOMPLETE and FAILED entries show flags 0x0, one the kernel has an answer for 0x2.
		if fields[2] == "0x0" {
			return neighbourSilent
		}
		return neighbourAnswered
	}
	return neighbourUnknown
}

func onLink(address netip.Addr) bool {
	networks, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, n := range networks {
		if p, ok := n.(*net.IPNet); ok && p.IP.To4() != nil && p.Contains(address.AsSlice()) {
			return true
		}
	}
	return false
}
