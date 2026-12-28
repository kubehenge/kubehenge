package provisioner

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// The bounds of a node's network interface options. Proxmox VE takes an MTU from 576, but capmox's
// webhook refuses one under 1280 because IPv6 does not work below it. Proxmox VE takes at most 64
// queues on a virtio interface.
const (
	MinNodeMTU   = 1280
	MaxNodeMTU   = 65520
	MaxNodeQueue = 64
	// defaultBridgeMTU is what a Linux bridge has where neither it nor its ports list an MTU.
	defaultBridgeMTU = 1500
	// vxlanOverhead is what VXLAN takes of its underlay's MTU.
	vxlanOverhead = 50
)

// BridgeMTUs reads the MTU of Proxmox VE bridges; *Proxmox is the real one.
type BridgeMTUs interface {
	// BridgeMTU is the smallest MTU the bridge has on those of the given nodes that are online (on
	// every online node when none are given), and false where it cannot be read.
	BridgeMTU(ctx context.Context, bridge string, nodes []string) (int, bool)
}

// pveNumber reads a number Proxmox VE sends as a string or as a number.
type pveNumber int

func (n *pveNumber) UnmarshalJSON(raw []byte) error {
	v, err := strconv.Atoi(strings.Trim(string(raw), `"`))
	if err != nil {
		return fmt.Errorf("reading %s as a number: %w", raw, err)
	}
	*n = pveNumber(v)
	return nil
}

// BridgeMTU implements BridgeMTUs. A node whose network cannot be read, such as one the controller's
// account may not audit, is left out.
func (p *Proxmox) BridgeMTU(ctx context.Context, bridge string, nodes []string) (int, bool) {
	var listed []pveNode
	if err := p.Client.Get(ctx, "/nodes", &listed); err != nil {
		return 0, false
	}
	smallest, found := 0, false
	zone := sync.OnceValues(func() (int, bool) { return p.zoneMTU(ctx, bridge) })
	for _, n := range listed {
		if n.Status != nodeOnline || (len(nodes) > 0 && !slices.Contains(nodes, n.Node)) {
			continue
		}
		b, ok := p.listedBridge(ctx, n.Node, bridge)
		if !ok {
			continue
		}
		mtu := b.mtu
		if b.vnet {
			set, fromUnderlay := zone()
			if set == 0 {
				continue
			}
			mtu = set
			// A VXLAN or EVPN zone with no MTU takes its underlay's less 50, on whichever interface
			// that is, so only what no interface of the node could carry is refused.
			if fromUnderlay {
				mtu = max(mtu, b.largest-vxlanOverhead)
			}
		}
		if !found || mtu < smallest {
			smallest = mtu
		}
		found = true
	}
	return smallest, found
}

// zoneMTU is the MTU of an SDN VNet's zone, 0 where it has none or cannot be read, and whether the
// zone leaves it to its underlay.
func (p *Proxmox) zoneMTU(ctx context.Context, vnet string) (int, bool) {
	kind, set, _ := p.vnetZone(ctx, vnet)
	mtu := pve.ZoneMTU(kind, set)
	return mtu, set == 0 && mtu != 0
}

// bridgeListing is a bridge in a node's network. A VNet is listed with no MTU, so it has the largest
// of any of the node's interfaces instead.
type bridgeListing struct {
	mtu, largest int
	vnet         bool
}

// listedBridge reads a bridge from a node's network, and false where the node does not list it or its
// network cannot be read.
func (p *Proxmox) listedBridge(ctx context.Context, node, bridge string) (bridgeListing, bool) {
	path := "/nodes/" + url.PathEscape(node) + "/network"
	var ifaces []pve.NetworkIface
	if err := p.Client.Get(ctx, path, &ifaces); err != nil {
		return bridgeListing{}, false
	}
	if mtu, ok := pve.BridgeMTUs(ifaces)[bridge]; ok {
		return bridgeListing{mtu: mtu}, true
	}
	largest := defaultBridgeMTU
	for _, i := range ifaces {
		largest = max(largest, int(i.MTU))
	}
	// Only this filter lists the VNets.
	var bridges []pve.NetworkIface
	if err := p.Client.Get(ctx, path+"?type=any_bridge", &bridges); err != nil {
		return bridgeListing{}, false
	}
	for _, b := range bridges {
		if b.Iface == bridge && b.Type == "vnet" {
			return bridgeListing{largest: largest, vnet: true}, true
		}
	}
	return bridgeListing{}, false
}

// vnetMTU is the MTU of an SDN VNet's zone, and false where the SDN config cannot be read or the zone
// has none.
func (p *Proxmox) vnetMTU(ctx context.Context, vnet string) (int, bool) {
	kind, set, ok := p.vnetZone(ctx, vnet)
	mtu := pve.ZoneMTU(kind, set)
	return mtu, ok && mtu != 0
}

// vnetZone is the type of an SDN VNet's zone and the MTU it sets, as applied.
func (p *Proxmox) vnetZone(ctx context.Context, vnet string) (string, int, bool) {
	var vnets []struct {
		VNet string `json:"vnet"`
		Zone string `json:"zone"`
	}
	if err := p.Client.Get(ctx, "/cluster/sdn/vnets", &vnets); err != nil {
		return "", 0, false
	}
	var zones []struct {
		Zone string    `json:"zone"`
		Type string    `json:"type"`
		MTU  pveNumber `json:"mtu"`
	}
	if err := p.Client.Get(ctx, "/cluster/sdn/zones?running=1", &zones); err != nil {
		return "", 0, false
	}
	for _, v := range vnets {
		if v.VNet != vnet {
			continue
		}
		for _, z := range zones {
			if z.Zone == v.Zone {
				return z.Type, int(z.MTU), true
			}
		}
	}
	return "", 0, false
}

// checkNodeNIC holds the interface options of a cluster's nodes to Proxmox VE's and capmox's bounds.
func checkNodeNIC(n *nodeNetwork) field.ErrorList {
	path := field.NewPath("spec", "topology", "variables").Key(networkVariable)
	var errs field.ErrorList
	if n.MTU != nil && (*n.MTU < MinNodeMTU || *n.MTU > MaxNodeMTU) {
		errs = append(errs, field.Invalid(path.Child("mtu"), *n.MTU, fmt.Sprintf("MTU: %d to %d", MinNodeMTU, MaxNodeMTU)))
	}
	if n.Queues != nil && (*n.Queues < 1 || *n.Queues > MaxNodeQueue) {
		errs = append(errs, field.Invalid(path.Child("queues"), *n.Queues, fmt.Sprintf("Queues: 1 to %d", MaxNodeQueue)))
	}
	return errs
}

// checkBridgeMTU refuses an interface MTU above the bridge's: its larger frames never pass.
func checkBridgeMTU(n *nodeNetwork, bridge int) *field.Error {
	if n.MTU == nil || *n.MTU <= bridge {
		return nil
	}
	return field.Invalid(field.NewPath("spec", "topology", "variables").Key(networkVariable).Child("mtu"), *n.MTU,
		fmt.Sprintf("The bridge %s has MTU %d. Use %d or less, or raise the bridge's MTU", n.Bridge, bridge, bridge))
}

// validateNodeNIC holds a cluster to its nodes' interface options when it is created and when its
// network changes: the bounds, then the bridge's MTU where Proxmox VE tells it.
func (v *ClusterValidator) validateNodeNIC(ctx context.Context, old, c *clusterv1.Cluster) field.ErrorList {
	if old != nil && !variableChanged(old, c, networkVariable) {
		return nil
	}
	n, set, err := optionalVariable[nodeNetwork](c, networkVariable)
	if err != nil || !set {
		// The class's schema refuses a network that is missing or malformed.
		return nil
	}
	if errs := checkNodeNIC(&n); len(errs) > 0 || n.MTU == nil || v.Hooks.Bridges == nil {
		return errs
	}
	allowed, _, _ := optionalVariable[[]string](c, allowedNodesVariable)
	bridge, readable := v.Hooks.Bridges.BridgeMTU(ctx, n.Bridge, allowed)
	if !readable {
		return nil
	}
	if err := checkBridgeMTU(&n, bridge); err != nil {
		return field.ErrorList{err}
	}
	return nil
}
