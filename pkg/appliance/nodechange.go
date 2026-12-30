package appliance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// MemberName is the name the module gives the VM of management member i.
func MemberName(i int) string { return moduleName + "-cp-" + strconv.Itoa(i) }

// memberIndex is the number a management VM's or node's name ends in.
var memberIndex = regexp.MustCompile(`^` + moduleName + `-cp-(\d+)$`)

// nodeOf is the node the settings give member i: the nodes are taken in turn.
func (s *Settings) nodeOf(i int) string { return s.Nodes[i%len(s.Nodes)] }

// nodeMove is a member whose VM runs on from and which the settings put on to.
type nodeMove struct {
	member   int
	from, to string
}

func (s *Settings) nodeMoves(placed []string) []nodeMove {
	if len(s.Nodes) == 0 {
		return nil
	}
	var moves []nodeMove
	for i, from := range placed {
		if to := s.nodeOf(i); from != "" && from != to {
			moves = append(moves, nodeMove{i, from, to})
		}
	}
	return moves
}

// keepsPlaced lets one member move per apply, never the first, whose host holds the backup volume,
// and only from a shared node to an empty one.
func (s *Settings) keepsPlaced(placed []string, p *problems) {
	moves := s.nodeMoves(placed)
	if len(moves) == 0 {
		return
	}
	if len(moves) > 1 {
		p.addf("Proxmox VE nodes: One management node moves at a time.")
		return
	}
	m := moves[0]
	held := func(node string) int { return countNode(placed, node) }
	switch {
	case m.member == 0:
		p.addf("Proxmox VE nodes: %s stays on %s, where the backup volume is.", MemberName(0), m.from)
	case held(m.from) <= 1:
		p.addf("Proxmox VE nodes: %s stays on %s. A move needs a node holding several management nodes.", MemberName(m.member), m.from)
	case held(m.to) > 0:
		p.addf("Proxmox VE nodes: %s already holds a management node.", m.to)
	}
}

func countNode(nodes []string, node string) int {
	n := 0
	for _, x := range nodes {
		if x == node {
			n++
		}
	}
	return n
}

// Moves tells whether the settings move a member that has a live node, for the rights a move needs.
func (s *Settings) Moves(placed []string) bool { return len(s.nodeMoves(placed)) > 0 }

// VMNodes is each member's VM's node, empty without a VM. Of two VMs with a member's name, such as
// a stale one on a removed node, the one on a node of clusterNodes wins.
func VMNodes(vms []pve.Member, clusterNodes []string, count int) []string {
	live := func(node string) bool { return len(clusterNodes) == 0 || slices.Contains(clusterNodes, node) }
	nodes := make([]string, count)
	for i := range vms {
		at := memberIndex.FindStringSubmatch(vms[i].Name)
		if at == nil || vms[i].Template != 0 {
			continue
		}
		if member, _ := strconv.Atoi(at[1]); member < count && (nodes[member] == "" || live(vms[i].Node) || !live(nodes[member])) {
			nodes[member] = vms[i].Node
		}
	}
	return nodes
}

// Placement is VMNodes without the removed nodes. A host outside a cluster lists no nodes, which
// proves none removed.
func Placement(vms []pve.Member, clusterNodes []string, count int) []string {
	placed := VMNodes(vms, clusterNodes, count)
	if len(clusterNodes) > 0 {
		for i, node := range placed {
			if !slices.Contains(clusterNodes, node) {
				placed[i] = ""
			}
		}
	}
	return placed
}

// NodeChangeNotes warns of the members the settings make again or move.
func (s *Settings) NodeChangeNotes(was *Settings, placed []string) []string {
	if was == nil || len(s.Nodes) == 0 || slices.Equal(s.Nodes, was.Nodes) {
		return nil
	}
	var notes []string
	again := false
	for i, node := range placed {
		if node != "" {
			continue
		}
		again = true
		notes = append(notes, fmt.Sprintf("%s is made again on %s with an empty disk and rejoins etcd.", MemberName(i), s.nodeOf(i)))
		if i == 0 {
			notes = append(notes, fmt.Sprintf("The backup volume on %s is lost unless its disk is on shared storage. A new one is made on %s.", was.nodeOf(0), s.nodeOf(0)))
		}
	}
	for _, m := range s.nodeMoves(placed) {
		notes = append(notes, fmt.Sprintf("%s moves to %s while running.", MemberName(m.member), m.to))
	}
	if !again {
		return notes
	}
	for node, held := range s.vmsOn() {
		if held > 1 {
			notes = append(notes, fmt.Sprintf("%s then holds %d of %d management nodes. Move one once a new node joins.", node, held, s.NodeCount()))
		}
	}
	return notes
}

// NodeChangeEtcd are the reasons etcd rules out the change of nodes now. set is read fresh.
func (s *Settings) NodeChangeEtcd(was *Settings, placed []string, set provisioner.EtcdSet) []string {
	if was == nil || len(s.Nodes) == 0 || slices.Equal(s.Nodes, was.Nodes) {
		return nil
	}
	healthy := healthyMembers(set)
	var again []int
	for i, node := range placed {
		if node == "" {
			again = append(again, i)
		}
	}
	var errs []string
	if len(again) > 0 {
		if 2*len(again) >= len(placed) {
			return []string{"etcd has lost its majority. Recreate the management cluster from a snapshot."}
		}
		for _, i := range again {
			if healthy[i] {
				errs = append(errs, fmt.Sprintf("%s still runs. Power off %s before replacing it.", MemberName(i), was.nodeOf(i)))
			}
		}
		if i := unhealthyLive(placed, healthy); i >= 0 {
			errs = append(errs, fmt.Sprintf("%s is not healthy. Replacing %s now would cost etcd its quorum.", MemberName(i), MemberName(again[0])))
		}
	}
	if moves := s.nodeMoves(placed); len(moves) > 0 {
		if i := unhealthyLive(placed, healthy); i >= 0 {
			errs = append(errs, fmt.Sprintf("%s is not healthy. Move %s once every management node is.", MemberName(i), MemberName(moves[0].member)))
		}
	}
	return errs
}

// healthyMembers is the health of each member of the set, by its number.
func healthyMembers(set provisioner.EtcdSet) map[int]bool {
	healthy := map[int]bool{}
	for _, m := range set.Members {
		if at := memberIndex.FindStringSubmatch(m.Machine); at != nil {
			i, _ := strconv.Atoi(at[1])
			healthy[i] = m.Healthy
		}
	}
	return healthy
}

// unhealthyLive is the first member that has a node and is not healthy, or -1.
func unhealthyLive(placed []string, healthy map[int]bool) int {
	for i, node := range placed {
		if node != "" && !healthy[i] {
			return i
		}
	}
	return -1
}

// gainedVMs counts the VMs each node takes on in a change of nodes: those made again and those moved.
func (s *Settings) gainedVMs(placed []string) map[string]int {
	gained := map[string]int{}
	if len(s.Nodes) == 0 {
		return gained
	}
	for i, node := range placed {
		if to := s.nodeOf(i); node != to {
			gained[to]++
		}
	}
	return gained
}

// NodeReads is what a change of the management nodes reads of Proxmox VE as the ticket's user.
type NodeReads interface {
	ClusterMembers(ctx context.Context, t *pve.Ticket) ([]string, error)
	PoolMembers(ctx context.Context, t *pve.Ticket, pool string) ([]pve.Member, error)
	Storages(ctx context.Context, t *pve.Ticket) ([]pve.Storage, error)
	VMDisks(ctx context.Context, t *pve.Ticket, node string, vmid int) ([]string, error)
	Nodes(ctx context.Context, t *pve.Ticket) ([]pve.Node, error)
	Privileges(ctx context.Context, t *pve.Ticket, path string) (pve.Privileges, error)
}

// MigratePrivilege is what Proxmox VE asks of whoever migrates a VM, on the management pool.
const MigratePrivilege = "VM.Migrate"

// NodeRefusalError is a refusal of the settings' nodes, as opposed to a failed read.
type NodeRefusalError struct{ error }

// NodeLister is what OfflineHost reads of Proxmox VE.
type NodeLister interface {
	Nodes(ctx context.Context, t *pve.Ticket) ([]pve.Node, error)
}

// OfflineHost refuses to replace a member whose node may return or cannot be proven gone.
func OfflineHost(ctx context.Context, r NodeLister, t *pve.Ticket, s *Settings, vms []pve.Member, members []string, unreadable bool) error {
	if len(s.Nodes) == 0 {
		return nil
	}
	nodes := VMNodes(vms, members, len(vms)+s.NodeCount())
	var listed []pve.Node
	for i, node := range nodes {
		if node == "" || node == s.nodeOf(i) {
			continue
		}
		if listed == nil {
			var err error
			if listed, err = r.Nodes(ctx, t); err != nil {
				return fmt.Errorf("reading the nodes: %w", err)
			}
		}
		at := slices.IndexFunc(listed, func(n pve.Node) bool { return n.Node == node })
		switch {
		case at < 0 && unreadable:
			return NodeRefusalError{fmt.Errorf("node %s is not in the Proxmox VE cluster. Replacing it needs Sys.Audit on /", node)}
		case at >= 0 && !listed[at].Online && slices.Contains(members, node):
			return NodeRefusalError{fmt.Errorf("node %s is offline. Start it, or remove it from the Proxmox VE cluster to replace its management node", node)}
		}
	}
	return nil
}

// EtcdUnread is what a change of nodes that needs etcd's health says while the interface has no
// client of the management cluster.
const EtcdUnread = "etcd cannot be read yet. Try again once the interface is connected to the management cluster"

// vmResource is the type of the resources that make a VM.
const vmResource = "proxmox_virtual_environment_vm"

// stateResource is a resource of OpenTofu's state, as `tofu state pull` prints it.
type stateResource struct {
	Module    string          `json:"module"`
	Mode      string          `json:"mode"`
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Instances []stateInstance `json:"instances"`
}

type stateAttributes struct {
	NodeName string `json:"node_name"`
	VMID     int    `json:"vm_id"`
	Name     string `json:"name"`
	// Image and KubernetesVersion are a talos_machine's and the talos_cluster's.
	Image             string `json:"image"`
	KubernetesVersion string `json:"kubernetes_version"`
}

type stateInstance struct {
	IndexKey   any             `json:"index_key"`
	Attributes stateAttributes `json:"attributes"`
}

// goneEntry is what the state holds on a node that left the Proxmox VE cluster.
type goneEntry struct {
	address, node string
	vmID          int
	// name is a VM's own name.
	name string
}

// address is how OpenTofu names the instance.
func (r *stateResource) address(index any) string {
	a := r.Type + "." + r.Name
	if r.Module != "" {
		a = r.Module + "." + a
	}
	switch k := index.(type) {
	case string:
		a += "[" + strconv.Quote(k) + "]"
	case float64:
		a += "[" + strconv.Itoa(int(k)) + "]"
	}
	return a
}

// foundNodes is what a run found of the management nodes before it saved anything.
type foundNodes struct {
	members, placed []string
	vms             []pve.Member
}

// The backup volume's store lets go of its disk within this: a look at the snapshots holds it for
// backupstore.LookLife, then come the sleeper's next turn and the detach.
var (
	moveDiskPoll = 10 * time.Second
	moveDiskWait = 5 * time.Minute
)

// diskHeldError is a member that cannot move while a volume's disk is attached to it.
type diskHeldError struct{ member string }

func (e *diskHeldError) Error() string {
	return e.member + " holds a volume's disk. Try again when the backup is done"
}

// checkNodes refuses a change of nodes before the settings are saved, since the next run would skip
// these checks. Recreation and recovery pass no was: they need no quorum. While a member to move
// holds a volume's disk, it waits and then checks everything again.
func (a *Appliance) checkNodes(ctx context.Context, j *Job, t *pve.Ticket, s, was *Settings) (*foundNodes, error) {
	if a.Reads == nil {
		return &foundNodes{}, nil
	}
	var (
		found   *foundNodes
		held    *diskHeldError
		err     error
		waiting bool
	)
	waitErr := wait.PollUntilContextTimeout(ctx, moveDiskPoll, moveDiskWait, true, func(context.Context) (bool, error) {
		found, err = a.readNodes(ctx, j, t, s, was)
		if !errors.As(err, &held) {
			return true, nil
		}
		if !waiting {
			waiting = true
			j.Add(fmt.Sprintf("Waiting for the backup to be done: %s holds a volume's disk, and moves once it is detached", held.member))
		}
		return false, nil
	})
	if waitErr != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("checking the management nodes: %w", ctx.Err())
	}
	return found, err
}

func (a *Appliance) readNodes(ctx context.Context, j *Job, t *pve.Ticket, s, was *Settings) (*foundNodes, error) {
	members, err := a.Reads.ClusterMembers(ctx, t)
	unreadable := errors.Is(err, pve.ErrForbidden)
	if err != nil && !unreadable {
		return nil, fmt.Errorf("reading the Proxmox VE cluster's nodes: %w", err)
	}
	vms, err := a.Reads.PoolMembers(ctx, t, modulePools[0])
	if err != nil {
		return nil, fmt.Errorf("reading the management VMs: %w", err)
	}
	// The members the running cluster has are the saved count, which the request counted too.
	known := s.NodeCount()
	if was != nil {
		known = was.NodeCount()
	}
	placed := Placement(vms, members, known)
	if err = a.recheckRules(ctx, t, s, was, vms, members, unreadable, placed); err != nil {
		return nil, err
	}
	if err = a.recheckEtcd(ctx, j, s, was, placed); err != nil {
		return nil, err
	}
	if len(members) > 0 {
		if gone := slices.DeleteFunc(slices.Clone(s.Nodes), func(n string) bool { return slices.Contains(members, n) }); len(gone) > 0 {
			return nil, fmt.Errorf("node %s is no longer in the Proxmox VE cluster. Choose the node that replaces it", gone[0])
		}
	}
	if err = a.checkMover(ctx, j, t, s, vms, placed); err != nil {
		return nil, err
	}
	return &foundNodes{members: members, placed: placed, vms: vms}, nil
}

// recheckEtcd reads etcd again before anything is removed, as it may have changed since the request.
func (a *Appliance) recheckEtcd(ctx context.Context, j *Job, s, was *Settings, placed []string) error {
	if a.ManagementEtcd == nil || was == nil || slices.Equal(s.Nodes, was.Nodes) {
		return nil
	}
	set, found, err := a.ManagementEtcd(ctx)
	if err != nil {
		return err
	}
	if !found {
		if a.Ready() && len(s.NodeChangeNotes(was, placed)) > 0 {
			return errors.New(EtcdUnread)
		}
		return nil
	}
	if errs := s.NodeChangeEtcd(was, placed, set); len(errs) > 0 {
		reason := "etcd changed since the request, so nothing was removed. " + strings.Join(errs, " ")
		j.Add(reason)
		return errors.New(reason)
	}
	return nil
}

func (a *Appliance) recheckRules(ctx context.Context, t *pve.Ticket, s, was *Settings, vms []pve.Member, members []string, unreadable bool, placed []string) error {
	if was != nil && a.Ready() {
		if err := s.KeepsFixed(was, placed); err != nil {
			return err
		}
	}
	if err := OfflineHost(ctx, a.Reads, t, s, vms, members, unreadable); err != nil {
		return err
	}
	if s.Moves(placed) {
		held, err := a.Reads.Privileges(ctx, t, "/pool/"+modulePools[0])
		if err != nil {
			return fmt.Errorf("reading the rights on the management pool: %w", err)
		}
		if !held[MigratePrivilege] {
			return fmt.Errorf("%s needs %s on /pool/%s", t.Username, MigratePrivilege, modulePools[0])
		}
	}
	return nil
}

func (a *Appliance) forgetGone(ctx context.Context, j *Job, env []string, c *foundNodes, count bool) error { //nolint:revive // count picks which rule applies, not a mode of one
	if len(c.members) == 0 {
		return nil
	}
	pulled, err := a.read(ctx, env, "state", "pull")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(pulled)) == "" {
		return nil
	}
	gone, err := goneEntries(pulled, c.members, c.vms)
	if err != nil {
		return err
	}
	if missing := countNode(c.placed, ""); count && len(gone) > 0 && 2*missing >= len(c.placed) {
		return errors.New("etcd has lost its majority. Recreate the management cluster from a snapshot")
	}
	if len(gone) == 0 {
		return nil
	}
	if count {
		if err = a.recheckGone(ctx, c.placed, gone); err != nil {
			return err
		}
	}
	args := []string{"state", "rm"}
	for _, g := range gone {
		if g.vmID != 0 {
			j.Add(fmt.Sprintf("Forgetting VM %d, left on %s. Its configuration stays in /etc/pve/nodes/%s/qemu-server/%d.conf", g.vmID, g.node, g.node, g.vmID))
		}
		args = append(args, g.address)
	}
	return a.tofu(ctx, j, env, plainLine, args...)
}

// recheckGone repeats etcd's check before a member is forgotten. A run cut off after it saved its
// nodes left no change of them for checkNodes to find.
func (a *Appliance) recheckGone(ctx context.Context, placed []string, gone []goneEntry) error {
	lost := map[int]goneEntry{}
	for _, g := range gone {
		if at := memberIndex.FindStringSubmatch(g.name); at != nil {
			if i, _ := strconv.Atoi(at[1]); i < len(placed) && placed[i] == "" {
				lost[i] = g
			}
		}
	}
	if a.ManagementEtcd == nil || len(lost) == 0 {
		return nil
	}
	set, found, err := a.ManagementEtcd(ctx)
	if err != nil {
		return err
	}
	if !found {
		if a.Ready() {
			return errors.New(EtcdUnread)
		}
		return nil
	}
	healthy := healthyMembers(set)
	down := unhealthyLive(placed, healthy)
	for i, g := range lost {
		if healthy[i] {
			return fmt.Errorf("%s still runs. Power off %s before replacing it", g.name, g.node)
		}
		if down >= 0 {
			return fmt.Errorf("%s is not healthy. Replacing %s now would cost etcd its quorum", MemberName(down), g.name)
		}
	}
	return nil
}

// goneEntries lists what the pulled state holds on nodes that are not members.
func goneEntries(pulled []byte, members []string, vms []pve.Member) ([]goneEntry, error) {
	var state struct {
		Resources []stateResource `json:"resources"`
	}
	var gone []goneEntry
	if err := json.Unmarshal(pulled, &state); err != nil {
		return nil, fmt.Errorf("reading the state: %w", err)
	}
	for i := range state.Resources {
		r := &state.Resources[i]
		if r.Mode != "managed" {
			continue
		}
		for _, in := range r.Instances {
			node := in.Attributes.NodeName
			if node == "" || slices.Contains(members, node) {
				continue
			}
			addr := r.address(in.IndexKey)
			if r.Type == vmResource && slices.ContainsFunc(vms, func(m pve.Member) bool { return m.VMID == in.Attributes.VMID && slices.Contains(members, m.Node) }) {
				continue
			}
			gone = append(gone, goneEntry{addr, node, in.Attributes.VMID, in.Attributes.Name})
		}
	}
	return gone, nil
}

// foreignDisk tells whether a disk of VM id is a volume's, as the CSI plugin names its disks, and
// not the VM's own.
func foreignDisk(volume string, id int) bool {
	return !strings.Contains(volume, fmt.Sprintf("vm-%d-disk-", id)) && !strings.Contains(volume, fmt.Sprintf("vm-%d-cloudinit", id))
}

// checkMover keeps a local volume disk where it is: a migration would take it out of its zone.
func (a *Appliance) checkMover(ctx context.Context, j *Job, t *pve.Ticket, s *Settings, vms []pve.Member, placed []string) error {
	moves := s.nodeMoves(placed)
	if len(moves) != 1 {
		return nil
	}
	m := moves[0]
	i := slices.IndexFunc(vms, func(v pve.Member) bool { return v.Name == MemberName(m.member) })
	if i < 0 {
		return nil
	}
	disks, err := a.Reads.VMDisks(ctx, t, vms[i].Node, vms[i].VMID)
	if err != nil {
		return fmt.Errorf("reading the configuration of VM %d: %w", vms[i].VMID, err)
	}
	storages, err := a.Reads.Storages(ctx, t)
	if err != nil {
		return fmt.Errorf("reading the storages: %w", err)
	}
	for _, d := range disks {
		storage, volume, _ := strings.Cut(d, ":")
		local := slices.ContainsFunc(storages, func(x pve.Storage) bool { return x.Storage == storage && x.Node == vms[i].Node && !x.Shared })
		if local && foreignDisk(volume, vms[i].VMID) {
			return &diskHeldError{MemberName(m.member)}
		}
	}
	j.Add(fmt.Sprintf("Moving %s to %s while it runs", MemberName(m.member), m.to))
	return nil
}
