package provisioner

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// capmox's webhook refuses an MTU under 1280 because IPv6 does not work below it.
// Proxmox VE takes at most 64 queues on a virtio interface.
const (
	MinNodeMTU       = 1280
	MaxNodeMTU       = 65520
	MaxNodeQueue     = 64
	defaultBridgeMTU = 1500
)

type BridgeMTUs interface {
	BridgeMTU(ctx context.Context, bridge string, nodes []string) (int, bool)
}

type pveNumber int

func (n *pveNumber) UnmarshalJSON(raw []byte) error {
	v, err := strconv.Atoi(strings.Trim(string(raw), `"`))
	if err != nil {
		return fmt.Errorf("reading %s as a number: %w", raw, err)
	}
	*n = pveNumber(v)
	return nil
}

func (p *Proxmox) BridgeMTU(ctx context.Context, bridge string, nodes []string) (int, bool) {
	var listed []pveNode
	if err := p.Client.Get(ctx, "/nodes", &listed); err != nil {
		return 0, false
	}
	smallest, found := 0, false
	zoneMTU, zoneRead := 0, false
	for _, n := range listed {
		if n.Status != nodeOnline || (len(nodes) > 0 && !slices.Contains(nodes, n.Node)) {
			continue
		}
		mtu, vnet, listed := p.listedBridge(ctx, n.Node, bridge)
		if !listed {
			continue
		}
		if vnet {
			// Proxmox VE lists a VNet with no MTU. Its zone has it.
			if !zoneRead {
				zoneMTU, _ = p.vnetMTU(ctx, bridge)
				zoneRead = true
			}
			if zoneMTU == 0 {
				continue
			}
			mtu = zoneMTU
		}
		if !found || mtu < smallest {
			smallest = mtu
		}
		found = true
	}
	return smallest, found
}

func (p *Proxmox) listedBridge(ctx context.Context, node, bridge string) (int, bool, bool) {
	path := "/nodes/" + url.PathEscape(node) + "/network"
	var ifaces []pve.NetworkIface
	if err := p.Client.Get(ctx, path, &ifaces); err != nil {
		return 0, false, false
	}
	if mtu, ok := pve.BridgeMTUs(ifaces)[bridge]; ok {
		return mtu, false, true
	}
	var bridges []pve.NetworkIface
	if err := p.Client.Get(ctx, path+"?type=any_bridge", &bridges); err != nil {
		return 0, false, false
	}
	for _, b := range bridges {
		if b.Iface == bridge && b.Type == "vnet" {
			return 0, true, true
		}
	}
	return 0, false, false
}

func (p *Proxmox) vnetMTU(ctx context.Context, vnet string) (int, bool) {
	var vnets []struct {
		VNet string `json:"vnet"`
		Zone string `json:"zone"`
	}
	if err := p.Client.Get(ctx, "/cluster/sdn/vnets", &vnets); err != nil {
		return 0, false
	}
	var zones []struct {
		Zone string    `json:"zone"`
		Type string    `json:"type"`
		MTU  pveNumber `json:"mtu"`
	}
	if err := p.Client.Get(ctx, "/cluster/sdn/zones", &zones); err != nil {
		return 0, false
	}
	for _, v := range vnets {
		if v.VNet != vnet {
			continue
		}
		for _, z := range zones {
			if z.Zone == v.Zone {
				mtu := pve.ZoneMTU(z.Type, int(z.MTU))
				return mtu, mtu != 0
			}
		}
	}
	return 0, false
}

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

func checkBridgeMTU(n *nodeNetwork, bridge int) *field.Error {
	if n.MTU == nil || *n.MTU <= bridge {
		return nil
	}
	return field.Invalid(field.NewPath("spec", "topology", "variables").Key(networkVariable).Child("mtu"), *n.MTU,
		fmt.Sprintf("The bridge %s has MTU %d. Use %d or less, or raise the bridge's MTU", n.Bridge, bridge, bridge))
}

func (v *ClusterValidator) validateNodeNIC(ctx context.Context, old, c *clusterv1.Cluster) field.ErrorList {
	if old != nil && !variableChanged(old, c, networkVariable) {
		return nil
	}
	n, set, err := optionalVariable[nodeNetwork](c, networkVariable)
	if err != nil || !set {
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
