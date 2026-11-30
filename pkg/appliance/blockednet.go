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
	// talosPort is the port the management nodes' Talos API listens on.
	talosPort = "50000"
	// probeTimeout bounds the one connection to each node after a failed run.
	probeTimeout = 3 * time.Second
	// managementVMPrefix starts the names of the management VMs, which the module numbers from 0.
	managementVMPrefix = "kubehenge-cp-"
)

// connectionErrors are the words of a failed connection to a node in OpenTofu's output.
var connectionErrors = []string{"no route to host", "i/o timeout", "connection refused"}

// neighbour is what the kernel's neighbour table holds for an address on the appliance's own network.
type neighbour int

const (
	// neighbourUnknown is no entry, an address off the appliance's network, or a system that cannot say.
	neighbourUnknown neighbour = iota
	neighbourAnswered
	// neighbourSilent is an INCOMPLETE or FAILED entry: the ARP requests got no answer.
	neighbourSilent
)

// reached is how one connection to a node ended.
type reached int

const (
	reachedUp reached = iota
	reachedRefused
	reachedNoRoute
	reachedTimeout
	reachedOther
)

// classifyDial sorts the error of a connection to a node's Talos API.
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

// blockedLine says what the probe of one node saw, or "" for a node that is up. It names a block
// between guests only where nothing answers ARP while Proxmox VE reports the VM running, which
// vmStatus says.
func blockedLine(address string, how reached, err error, arp neighbour, vmStatus string) string {
	var seen string
	switch how {
	case reachedUp:
		return ""
	case reachedRefused:
		return fmt.Sprintf("Node %s is reachable, but it refused a connection on port %s. The address answers and the port is closed, so Talos is not up yet or something blocks the port.", address, talosPort)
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

// failedToReachNode says whether a failed run's error or log shows a connection to a node's Talos
// API that failed.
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

// explainBlockedNetwork adds, after a failed run that could not reach a node, one line for each
// management node that does not answer on the Talos port, with what the one connection to it saw.
// It adds nothing for a cancelled run, and the probes run at once, so that it costs a few seconds.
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

// vmStatuses is the status Proxmox VE reports for each qemu VM by name, or none where it cannot be asked.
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
