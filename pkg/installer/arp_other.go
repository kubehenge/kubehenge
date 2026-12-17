//go:build !linux

package installer

import (
	"context"
	"net/netip"
)

func ProbeARP(context.Context, string, netip.Addr) (bool, error) { return false, errNoProbe }
