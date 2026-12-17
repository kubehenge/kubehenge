//go:build !linux

package appliance

import "net/netip"

func NeighbourMAC(netip.Addr) string { return "" }

func systemNeighbour(netip.Addr) neighbour { return neighbourUnknown }
