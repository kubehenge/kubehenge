package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type vmMTUs interface {
	NodeMTUs(ctx context.Context, pool string, online []Node) (map[string]int, error)
}

func (p *Placer) annotate(ctx context.Context, c *clusterv1.Cluster, key, value string) {
	if c.Annotations[key] == value {
		return
	}
	var v *string
	if value != "" {
		v = &value
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{key: v}}})
	if err != nil {
		ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "encoding an annotation", "annotation", key)
		return
	}
	target := &clusterv1.Cluster{}
	target.Namespace, target.Name = c.Namespace, c.Name
	if err := p.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
		if ctx.Err() == nil {
			ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "recording an annotation", "annotation", key, "cluster", client.ObjectKeyFromObject(c))
		}
	}
}

func (p *Placer) markVersions(ctx context.Context, c *clusterv1.Cluster, online []Node) {
	p.annotate(ctx, c, ProxmoxVersionsAnnotation, versionNote(online))
}

func (p *Placer) clearNewer(c *clusterv1.Cluster) {
	delete(p.newer, client.ObjectKeyFromObject(c).String())
}

func (p *Placer) sayNewer(c *clusterv1.Cluster, online []Node) {
	key := client.ObjectKeyFromObject(c).String()
	was := p.newer[key]
	if p.newer == nil {
		p.newer = map[string]bool{}
	}
	p.newer[key] = true
	if was || p.Events == nil {
		return
	}
	p.Events.Eventf(c, nil, corev1.EventTypeWarning, "ProxmoxVersionsMixed", "Place",
		"No older Proxmox VE node has room for the cluster's machines (%s), so new VMs may start on a newer node. A VM started there cannot move back to an older node",
		strings.ReplaceAll(strings.ReplaceAll(versionNote(online), "=", ": "), ";", ", "))
}

func (p *Placer) markMTUs(ctx context.Context, c *clusterv1.Cluster, online []Node) {
	reader, ok := p.Nodes.(vmMTUs)
	if !ok || p.WorkloadPool == "" {
		return
	}
	names, err := NamesFor(p.WorkloadPool, c.Namespace, c.Name)
	if err != nil {
		return
	}
	mtus, err := reader.NodeMTUs(ctx, names.Pool, online)
	if err != nil {
		ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "reading the cluster's VM interface sizes", "cluster", client.ObjectKeyFromObject(c))
		return
	}
	p.annotate(ctx, c, NodeMTUsAnnotation, mtuNote(mtus))
}

func mtuNote(mtus map[string]int) string {
	distinct := map[int]bool{}
	for _, m := range mtus {
		distinct[m] = true
	}
	if len(distinct) <= 1 {
		return ""
	}
	nodes := make([]string, 0, len(mtus))
	for n := range mtus {
		nodes = append(nodes, n)
	}
	slices.Sort(nodes)
	pairs := make([]string, len(nodes))
	for i, n := range nodes {
		pairs[i] = n + "=" + strconv.Itoa(mtus[n])
	}
	return strings.Join(pairs, ",")
}

type NodeMTU struct {
	Node string
	MTU  int
}

func ParseNodeMTUs(note string) []NodeMTU {
	var out []NodeMTU
	for pair := range strings.SplitSeq(note, ",") {
		node, value, ok := strings.Cut(pair, "=")
		mtu, err := strconv.Atoi(value)
		if ok && err == nil && node != "" {
			out = append(out, NodeMTU{Node: node, MTU: mtu})
		}
	}
	return out
}

func (p *Proxmox) NodeMTUs(ctx context.Context, pool string, online []Node) (map[string]int, error) {
	// The guest agent's network-get-interfaces carries no MTU, so this is the one Proxmox VE gives the VM's first interface.
	var vms []struct {
		VMID     int64     `json:"vmid"`
		Node     string    `json:"node"`
		Pool     string    `json:"pool"`
		Type     string    `json:"type"`
		Template pveNumber `json:"template"`
	}
	if err := p.Client.Get(ctx, "/cluster/resources?type=vm", &vms); err != nil {
		return nil, fmt.Errorf("listing the VMs: %w", err)
	}
	major := map[string]int{}
	for _, n := range online {
		major[n.Name] = n.Major
	}
	bridges := map[string]int{}
	out := map[string]int{}
	for _, vm := range vms {
		if vm.Pool != pool || vm.Type != "qemu" || vm.Template != 0 {
			continue
		}
		var config map[string]any
		path := "/nodes/" + url.PathEscape(vm.Node) + "/qemu/" + strconv.FormatInt(vm.VMID, 10) + "/config"
		if err := p.Client.Get(ctx, path, &config); err != nil {
			continue
		}
		net0, ok := config["net0"].(string)
		if !ok {
			continue
		}
		bridge, set := net0Settings(net0)
		mtu := set
		if mtu <= 1 {
			mtu = defaultBridgeMTU
			if set == 1 || major[vm.Node] >= newestBridgeMTUMajor {
				mtu = p.cachedBridgeMTU(ctx, bridges, vm.Node, bridge)
			}
		}
		if have, ok := out[vm.Node]; !ok || mtu < have {
			out[vm.Node] = mtu
		}
	}
	return out, nil
}

const newestBridgeMTUMajor = 9

func net0Settings(net0 string) (string, int) {
	bridge, set := "", 0
	for part := range strings.SplitSeq(net0, ",") {
		switch key, value, _ := strings.Cut(part, "="); key {
		case "bridge":
			bridge = value
		case "mtu":
			set, _ = strconv.Atoi(value)
		}
	}
	return bridge, set
}

func (p *Proxmox) cachedBridgeMTU(ctx context.Context, known map[string]int, node, bridge string) int {
	key := node + "/" + bridge
	if m, ok := known[key]; ok {
		return m
	}
	m := defaultBridgeMTU
	if mtu, vnet, listed := p.listedBridge(ctx, node, bridge); listed {
		m = mtu
		if z, ok := p.vnetMTU(ctx, bridge); vnet && ok {
			m = z
		}
	}
	known[key] = m
	return m
}
