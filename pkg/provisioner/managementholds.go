package provisioner

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
)

const (
	holderManagementNode = "a management node's address"
	holderManagementAPI  = "the management cluster's API address"
	holderAppliance      = "the appliance's address"
)

func nodeHolder(name string) string {
	if name == "" {
		return holderManagementNode
	}
	return "management node " + name
}

type HeldAddress struct {
	Address netip.Addr
	Holder  string
	Segment string
}

type ManagementHolds interface {
	Held(ctx context.Context) ([]HeldAddress, error)
}

var _ ManagementHolds = &FirewallSources{}

func (f *FirewallSources) Held(ctx context.Context) ([]HeldAddress, error) {
	management := ""
	if f.Bridge != "" {
		management = fmt.Sprintf("%s/%d", f.Bridge, f.VLAN)
	}
	var held []HeldAddress
	add := func(text, holder, segment string) {
		if a, err := netip.ParseAddr(strings.TrimSpace(text)); err == nil && a.Zone() == "" && segment != "" {
			held = append(held, HeldAddress{Address: a.Unmap(), Holder: holder, Segment: segment})
		}
	}
	for _, a := range f.Management {
		add(a, nodeHolder(f.Nodes[a]), management)
	}
	if u, err := url.Parse(f.API); err == nil && u.Hostname() != "" {
		add(u.Hostname(), holderManagementAPI, management)
	}
	own, segments, err := f.appliance(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range own {
		segment, ok := segments[a]
		if !ok {
			segment = management
		}
		add(a, holderAppliance, segment)
	}
	return held, nil
}

func checkManagementAddresses(cluster *clusterv1.Cluster, held []HeldAddress) error {
	if len(held) == 0 {
		return nil
	}
	own, err := addressesOf(cluster)
	if err != nil {
		return nil //nolint:nilerr // the other check names it
	}
	var problems []string
	for _, h := range held {
		if h.Segment != own.segment {
			continue
		}
		a := addressSpan{h.Address, h.Address}
		for _, m := range own.machines {
			if m.overlaps(a) {
				problems = append(problems, fmt.Sprintf("node addresses %s include %s, which is %s", m, h.Address, h.Holder))
			}
		}
		if own.endpoint.overlaps(a) {
			problems = append(problems, fmt.Sprintf("control-plane endpoint %s is %s", own.endpoint, h.Holder))
		}
		for _, s := range own.services {
			if s.overlaps(a) {
				problems = append(problems, fmt.Sprintf("load-balancer addresses %s include %s, which is %s", s, h.Address, h.Holder))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(problems, ", "))
}

func (h *Hooks) checkManagement(ctx context.Context, cluster *clusterv1.Cluster) error {
	holds, ok := h.Management.(ManagementHolds)
	if !ok {
		return nil
	}
	held, err := holds.Held(ctx)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "reading the addresses the management side holds")
		return nil
	}
	return checkManagementAddresses(cluster, held)
}
