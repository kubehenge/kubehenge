package installer

import (
	"context"
	"errors"
	"net/netip"
	"strings"
)

type AddrState int

const (
	AddrUnchecked AddrState = iota
	AddrFree
	AddrInUse
)

type AddrCheck struct {
	State  AddrState
	Detail string
}

func (c AddrCheck) Taken() bool { return c.State == AddrInUse }

func (c AddrCheck) Text() string { return c.Outcome() + ", " + c.Detail }

func (c AddrCheck) Outcome() string {
	switch c.State {
	case AddrFree:
		return "free"
	case AddrInUse:
		return "in use"
	case AddrUnchecked:
	}
	return "not checked"
}

var errNoProbe = errors.New("this system cannot send ARP probes")

type Link struct {
	Dev       string
	Witness   string
	NodeHolds bool
}

func (n *Node) CheckAddress(ctx context.Context, address string, l Link) AddrCheck {
	dev, witness := l.Dev, l.Witness
	if dev == "" {
		return AddrCheck{AddrUnchecked, "this node has no interface on the network to ask"}
	}
	listed := AddrCheck{AddrInUse, "this node's neighbour table lists it"}
	// The kernel keeps an entry REACHABLE for up to 45 seconds after its holder is gone, such as a
	// container just deleted, so the probe decides. Where the probe cannot, the entry still counts.
	remembered := false
	if out, err := n.run(ctx, "ip", "neigh", "show", address, "dev", dev); err == nil {
		state := neighbourState(out)
		if state == "PERMANENT" {
			return listed
		}
		remembered = neighbourHolds(state) || state == "STALE" || state == "DELAY" || state == "PROBE"
	}
	unchecked := func(why string) AddrCheck {
		if remembered {
			return listed
		}
		return AddrCheck{AddrUnchecked, why}
	}
	target, err := netip.ParseAddr(address)
	if err != nil || n.Probe == nil {
		return unchecked(errNoProbe.Error())
	}
	answered, perr := n.Probe(ctx, dev, target)
	if perr != nil {
		return unchecked(perr.Error())
	}
	if answered {
		return AddrCheck{AddrInUse, "it answered an ARP probe on " + dev}
	}
	if l.NodeHolds {
		return AddrCheck{AddrFree, "no answer to an ARP probe on " + dev}
	}
	if witness == "" {
		return unchecked("no gateway to test the probe against")
	}
	w, err := netip.ParseAddr(witness)
	if err != nil {
		return unchecked("no gateway to test the probe against")
	}
	if heard, werr := n.Probe(ctx, dev, w); werr != nil || !heard {
		return unchecked("the gateway " + witness + " does not answer a probe either")
	}
	return AddrCheck{AddrFree, "no answer to an ARP probe on " + dev + ", while the gateway answers one"}
}

func neighbourState(out string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

func neighbourHolds(state string) bool { return state == "REACHABLE" || state == "PERMANENT" }
