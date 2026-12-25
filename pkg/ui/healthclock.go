package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// clockProbeAsks is how many Talos nodes are asked about their clock at once.
const clockProbeAsks = 8

// readTalosClocks asks each node of a Talos cluster whether its clock is synced, as the cluster's
// talosconfig. Talos shows that on its own API alone: it sets no condition on the Node. A node that
// does not answer says nothing, so a cluster whose Talos API is out of reach shows no clock rows.
func (s *Server) readTalosClocks(ctx context.Context, kube client.Client, c *clusterv1.Cluster, wl *workloadRead) {
	if !provisioner.IsTalosCluster(c) || len(wl.nodes) == 0 {
		return
	}
	raw, err := provisioner.TalosconfigOf(ctx, kube, c.Namespace, c.Name)
	if err != nil {
		return
	}
	probe := s.TalosClock
	if probe == nil {
		probe = provisioner.ProbeTalosClock
	}
	var mu sync.Mutex
	wl.unsynced = map[string]bool{}
	sem := make(chan struct{}, clockProbeAsks)
	var wg sync.WaitGroup
	for i := range wl.nodes {
		address := internalAddress(&wl.nodes[i])
		name := wl.nodes[i].Name
		if address == "" {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			pctx, cancel := context.WithTimeout(ctx, healthDeadline)
			defer cancel()
			if synced, err := probe(pctx, raw, address); err == nil && !synced {
				mu.Lock()
				wl.unsynced[name] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
}

func internalAddress(n *corev1.Node) string {
	i := slices.IndexFunc(n.Status.Addresses, func(a corev1.NodeAddress) bool { return a.Type == corev1.NodeInternalIP })
	if i < 0 {
		return ""
	}
	return n.Status.Addresses[i].Address
}

// clockSyncAttention warns about a Talos node whose time sync has not succeeded. Talos waits for it
// before it signs the cluster's certificates, so the node boots on after five minutes without.
func clockSyncAttention(a *attention, v *nodeView, unsynced map[string]bool) {
	if !unsynced[v.Name] {
		return
	}
	a.addMachine(v.Machine, severityWarning, roleWord(v.Role)+" "+v.Name+": clock not synced",
		"The node reaches no time server. Open UDP 123 from the nodes or set the cluster's time servers.", time.Time{})
}

// nodeClockWarn is how far a Proxmox VE node's clock may be from the controller's.
const nodeClockWarn = clockSkewLimit

// memberQEMU is the type of a pool member that is a virtual machine.
const memberQEMU = "qemu"

// poolNodes are the Proxmox VE nodes that run the VMs of a cluster's pool, by name. The page and the
// fleet's summary both read them here, so that they list the same warnings. A pool the user may not
// audit, or that does not answer, has none.
func (s *Server) poolNodes(ctx context.Context, u user, poolPath string) []string {
	members, err := s.Accounts.PoolMembers(ctx, u.ticket, strings.TrimPrefix(poolPath, "/pool/"))
	if err != nil {
		return nil
	}
	var names []string
	for i := range members {
		if m := &members[i]; m.Type == memberQEMU && m.Template == 0 && m.Node != "" && !slices.Contains(names, m.Node) {
			names = append(names, m.Node)
		}
	}
	slices.Sort(names)
	return names
}

// addOfflineNodes adds an error for each Proxmox VE node that runs one of the cluster's VMs and is
// offline, which Cluster API and the cluster itself take a while to notice. A user who cannot read the
// nodes sees none. A node that answered one forwarded call badly still runs its VMs, so it is no
// error of the cluster's.
func (s *Server) addOfflineNodes(ctx context.Context, u user, poolPath string, v *healthView) {
	names := s.poolNodes(ctx, u, poolPath)
	if len(names) == 0 {
		return
	}
	nodes, err := s.Accounts.Nodes(ctx, u.ticket)
	if err != nil {
		return
	}
	var a attention
	for i := range nodes {
		if n := &nodes[i]; n.Offline() && slices.Contains(names, n.Node) {
			a.add(severityError, sectionNodes, "Proxmox VE node "+n.Node+" is offline",
				"The cluster's VMs on it are down, whatever the cluster last reported.", time.Time{})
		}
	}
	v.addAttention(a)
}

// addAttention adds what the user's own reads found to the shared page, and the verdict follows.
func (v *healthView) addAttention(a attention) {
	if len(a) == 0 {
		return
	}
	v.Attention = append(v.Attention, a...)
	slices.SortStableFunc(v.Attention, func(x, y attentionView) int { return severityRank(x.Severity) - severityRank(y.Severity) })
	if v.Verdict == verdictHealthy || v.Verdict == verdictChanging {
		v.Verdict = verdictDegraded
	}
}

// addCrowding adds a warning when one Proxmox VE node runs most of the cluster's control-plane VMs,
// since losing it then costs etcd its quorum. A user who cannot read the pool's VMs sees none, and
// neither does a control plane in a roll, whose new machine is there beside the one it replaces.
func (s *Server) addCrowding(ctx context.Context, u user, c *clusterv1.Cluster, poolPath string, v *healthView) {
	members, err := s.Accounts.PoolMembers(ctx, u.ticket, strings.TrimPrefix(poolPath, "/pool/"))
	if err != nil {
		return
	}
	vms := s.newVMSet(ctx, u.kube, c, members)
	perNode := map[string]int{}
	total := 0
	for i := range v.Nodes.Items {
		n := &v.Nodes.Items[i]
		if n.Role != controlPlaneRole {
			continue
		}
		total++
		if vm, ok := vms.of(n.vmName); ok && vm.Node != "" {
			perNode[vm.Node]++
		}
	}
	if r := c.Spec.Topology.ControlPlane.Replicas; r != nil && total > int(*r) {
		return
	}
	var a attention
	for _, node := range slices.Sorted(maps.Keys(perNode)) {
		if count := perNode[node]; count >= 2 && count*2 > total {
			a.add(severityWarning, sectionNodes, fmt.Sprintf("Proxmox VE node %s runs %d of %d control-plane machines", node, count, total),
				"Losing it stops the control plane. Migrate one to another node.", time.Time{})
		}
	}
	v.addAttention(a)
}

// addNodeClocks adds a warning for each Proxmox VE node that runs one of the cluster's VMs and whose
// clock is over nodeClockWarn from this machine's. Proxmox VE shows a node's time to users with
// Sys.Audit on the node, so a user without it sees nothing, and a node that does not answer is left
// out. The nodes are asked with the user's own ticket.
func (s *Server) addNodeClocks(ctx context.Context, u user, poolPath string, v *healthView) {
	names := s.poolNodes(ctx, u, poolPath)
	found, asked := s.nodeSkews(ctx, u, names)
	var a attention
	for i, name := range names {
		if asked[i] && found[i].Abs() > nodeClockWarn {
			direction := "ahead of"
			if found[i] < 0 {
				direction = "behind"
			}
			a.add(severityWarning, sectionNodes, "Proxmox VE node "+name+" clock is off by "+found[i].Abs().Round(time.Second).String(),
				name+"'s clock is "+found[i].Abs().Round(time.Second).String()+" "+direction+" Kubehenge. Its VMs start with that clock, and sign-ins fail when nodes differ by over "+strconv.Itoa(proxmoxTicketGraceMinutes)+" minutes.", time.Time{})
		}
	}
	v.addAttention(a)
}

// nodeSkews asks each node for its time and returns how far it is ahead of this machine. A node that
// did not answer has false in asked.
func (s *Server) nodeSkews(ctx context.Context, u user, names []string) ([]time.Duration, []bool) {
	found := make([]time.Duration, len(names))
	asked := make([]bool, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			rctx, cancel := context.WithTimeout(ctx, healthDeadline)
			defer cancel()
			asked0 := s.now()
			theirs, err := s.Accounts.NodeTime(rctx, u.ticket, name)
			if err != nil {
				if !errors.Is(err, pve.ErrForbidden) {
					s.Log.DebugContext(ctx, "reading a Proxmox VE node's time", "node", name, "error", err)
				}
				return
			}
			found[i], asked[i] = theirs.Sub(asked0), true
		})
	}
	wg.Wait()
	return found, asked
}

// proxmoxTicketGraceMinutes is how far a ticket's age may be negative on a node whose clock is behind
// the node that signed it (auth_graceperiod in pve-access-control).
const proxmoxTicketGraceMinutes = 5
