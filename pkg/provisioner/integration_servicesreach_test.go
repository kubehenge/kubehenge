//go:build integration

package provisioner

import (
	"context"
	"net"
	"strings"
	"testing"
)

// An address of this host: the API server proxies to no loopback one.
func ownAddress(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addresses {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && ip.IP.IsGlobalUnicast() {
			return ip.IP.String()
		}
	}
	t.Fatal("this host has no address the API server would proxy to")
	return ""
}

func TestIntegrationTheAPIServerDialsTheRegistry(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, _ := startAPIConfig(t)
	address := ownAddress(t)
	// Nothing listens there, so an API server that tried says so.
	err := ReachRegistry(context.Background(), cfg, address)
	if err == nil || !strings.Contains(err.Error(), "dial tcp "+net.JoinHostPort(address, "32380")) {
		t.Fatalf("the API server did not try to reach the registry: %v", err)
	}
}
