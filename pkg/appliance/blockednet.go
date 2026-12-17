package appliance

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	talosPort          = "50000"
	probeTimeout       = 3 * time.Second
	managementVMPrefix = "kubehenge-cp-"
)

var connectionErrors = []string{"no route to host", "i/o timeout", "connection refused"}

type neighbour int

const (
	neighbourUnknown neighbour = iota
	neighbourAnswered
	neighbourSilent
)

type reached int

const (
	reachedUp reached = iota
	reachedRefused
	reachedNoRoute
	reachedTimeout
	reachedOther
)

func classifyDial(err error) reached {
	var netErr net.Error
	switch {
	case err == nil:
		return reachedUp
	case errors.Is(err, syscall.ECONNREFUSED):
		return reachedRefused
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return reachedNoRoute
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return reachedTimeout
	}
	return reachedOther
}

func blockedLine(address string, how reached, err error, arp neighbour, vmStatus string) string {
	var seen string
	switch how {
	case reachedUp:
		return ""
	case reachedRefused:
		return fmt.Sprintf("Node %s answers, but port %s is closed, so Talos is not up yet or something blocks the port.", address, talosPort)
	case reachedNoRoute:
		seen = "cannot be reached at all (no route to host on port " + talosPort + ")"
	case reachedTimeout:
		seen = fmt.Sprintf("cannot be reached at all (no answer on port %s within %d seconds, so traffic is dropped on the way)", talosPort, probeTimeout/time.Second)
	case reachedOther:
		seen = "could not connect on port " + talosPort + ": " + err.Error()
	}
	line := fmt.Sprintf("Node %s: %s.", address, seen)
	if arp != neighbourSilent {
		return line
	}
	line += " Nothing answers ARP for it on the appliance's own network."
	if vmStatus == "running" {
		line += " Proxmox VE reports its VM running, so the network between guests seems to block it. Check the switch or firewall for isolation between VMs."
	}
	return line
}

func failedToReachNode(err error, log []string) bool {
	text := strings.ToLower(err.Error() + "\n" + strings.Join(log, "\n"))
	if !strings.Contains(text, ":"+talosPort) {
		return false
	}
	for _, words := range connectionErrors {
		if strings.Contains(text, words) {
			return true
		}
	}
	return false
}

func (a *Appliance) explainBlockedNetwork(ctx context.Context, j *Job, s *Settings, t *pve.Ticket, err error) {
	if ctx.Err() != nil || !failedToReachNode(err, j.Log()) {
		return
	}
	var addresses []netip.Addr
	for _, cidr := range s.addressesOf(s.Families()[0]) {
		if p, perr := netip.ParsePrefix(cidr); perr == nil {
			addresses = append(addresses, p.Addr())
		}
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout+waitsTimeout/2)
	defer cancel()
	type result struct {
		how reached
		err error
		arp neighbour
	}
	results := make([]result, len(addresses))
	var wg sync.WaitGroup
	for i, address := range addresses {
		wg.Go(func() {
			dial, stop := context.WithTimeout(ctx, probeTimeout)
			defer stop()
			conn, derr := a.dialNode(dial, net.JoinHostPort(address.String(), talosPort))
			if derr == nil {
				_ = conn.Close()
			}
			results[i] = result{classifyDial(derr), derr, a.neighbourOf(address)}
		})
	}
	wg.Wait()
	var status map[string]string
	for i, r := range results {
		if r.how == reachedUp {
			continue
		}
		if status == nil {
			status = a.vmStatuses(ctx, t)
		}
		j.Add(blockedLine(addresses[i].String(), r.how, r.err, r.arp, status[fmt.Sprintf("%s%d", managementVMPrefix, i)]))
	}
}

func (a *Appliance) dialNode(ctx context.Context, address string) (net.Conn, error) {
	if a.dial != nil {
		return a.dial(ctx, "tcp", address)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", address) //nolint:wrapcheck // classifyDial reads the error as it is
}

func (a *Appliance) neighbourOf(address netip.Addr) neighbour {
	if a.neighbours != nil {
		return a.neighbours(address)
	}
	return systemNeighbour(address)
}

func (a *Appliance) vmStatuses(ctx context.Context, t *pve.Ticket) map[string]string {
	if a.vmStatus != nil {
		return a.vmStatus(ctx, t)
	}
	c, err := pve.ConnectSession(pve.Config{URL: a.ProxmoxURL, CAFile: a.ProxmoxCAFile, Insecure: a.ProxmoxInsecure}, t)
	if err != nil {
		return nil
	}
	var vms []struct {
		Name   string `json:"name"`
		Type   string `json:"type"`
		Status string `json:"status"`
	}
	if err := c.Get(ctx, "/cluster/resources?type=vm", &vms); err != nil {
		return nil
	}
	statuses := map[string]string{}
	for _, v := range vms {
		if v.Type == "qemu" && statuses[v.Name] != "running" {
			statuses[v.Name] = v.Status
		}
	}
	return statuses
}
