//go:build linux

package appliance

import (
	"net"
	"net/netip"
	"os"
	"strings"
)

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

func macIn(table string, address netip.Addr) string {
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[0] == address.String() && fields[2] != "0x0" {
			return strings.ToLower(fields[3])
		}
	}
	return ""
}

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
