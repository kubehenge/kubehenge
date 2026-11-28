//go:build !linux

package appliance

import "net/netip"

// systemNeighbour is unknown off Linux, where there is no appliance to ask.
func systemNeighbour(netip.Addr) neighbour { return neighbourUnknown }
