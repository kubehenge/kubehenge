package appliance

import (
	"context"
	"net"
	"net/netip"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

type APIRoute struct {
	Endpoints []netip.Addr
	Sources   []netip.Addr
	Port      string
}

func RouteToAPI(ctx context.Context, endpoint string) APIRoute {
	endpoints, port := pve.EndpointAddresses(ctx, endpoint)
	route := APIRoute{Port: port}
	var dialer net.Dialer
	for _, ip := range endpoints {
		conn, derr := dialer.DialContext(ctx, "udp", net.JoinHostPort(ip.String(), port))
		if derr != nil {
			continue
		}
		local, ok := conn.LocalAddr().(*net.UDPAddr)
		_ = conn.Close()
		if !ok {
			continue
		}
		if src, ok := netip.AddrFromSlice(local.IP); ok {
			route.Endpoints = append(route.Endpoints, ip)
			route.Sources = append(route.Sources, src.Unmap())
		}
	}
	return route
}
