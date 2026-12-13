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

// nodeMoves lists the members whose VM has a live node that the settings change. A member without
// one is made again on the node the settings give it, so it is no move.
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

// keepsPlaced holds the member rule: a member stays on the node its VM is on. The exceptions are a
// member without a live node, which may go to any node, and one planned move per apply. That move is
// never the first member, whose host holds the backup volume, and goes from a node that holds more
// than one member to a node that holds none, so a move can only spread.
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
		p.addf("Proxmox VE nodes: %s stays on %s, where its VM runs. %s holds only %s.", MemberName(m.member), m.from, m.from, MemberName(m.member))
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

// VMNodes is the node Proxmox VE lists the VM of each of the count management members on, empty
// where a member has no VM. vms are the VMs of the management pool. Where two VMs bear a member's
// name, as a replaced one left on a node removed from the cluster does, the one on a node of
// clusterNodes wins, whatever the order. An empty clusterNodes proves no node gone.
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

// Placement is the live node of each of the count management members: where its VM runs, unless
// the cluster no longer lists that node. A node outside a cluster lists no members, which proves no
// node gone.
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

// NodeChangeNotes are the warnings of what the settings do to the management members the cluster
// has: those made again, those moved and the host that then holds more than one. A list that is
// unchanged needs none: a VM that is lost is made again by any apply.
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

// NodeChangeEtcd are the reasons the etcd of the management cluster rules out the change of nodes
// now. set is the members' health, read fresh. A member made again is removed from etcd and joins
// anew, so the others must all be healthy, and the one made again must not run. A move needs every
// member healthy.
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

// OfflineHost refuses the replacement of a member whose node is still listed but does not answer, or
// is missing from what the session sees: such a node may return, or cannot be proven gone. members
// are the cluster's nodes, and unreadable tells that the session may not read them.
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
}

type stateInstance struct {
	IndexKey   any             `json:"index_key"`
	Attributes stateAttributes `json:"attributes"`
}

// goneEntry is what the state holds on a node that left the Proxmox VE cluster.
type goneEntry struct {
	address, node string
	vmID          int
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

// changeNodes readies the state for the settings' nodes, from what Proxmox VE says now. It refuses
// a list that still names a node the cluster no longer has, forgets what the state holds on such
// a node, since OpenTofu can neither read nor destroy there, and checks that a member to be moved
// carries no disk of a volume. A non-nil was, the settings the run replaces, makes it refuse to
// forget a node's members while the majority of them, those with no VM included, would be made
// again, as there is no quorum to keep then, which the recreation and recovery runs do not need,
// and has it read etcd afresh once more before it removes anything.
func (a *Appliance) changeNodes(ctx context.Context, j *Job, env []string, t *pve.Ticket, s, was *Settings) error {
	count := was != nil
	if a.Reads == nil {
		return nil
	}
	members, err := a.Reads.ClusterMembers(ctx, t)
	unreadable := errors.Is(err, pve.ErrForbidden)
	if err != nil && !unreadable {
		return fmt.Errorf("reading the Proxmox VE cluster's nodes: %w", err)
	}
	vms, err := a.Reads.PoolMembers(ctx, t, modulePools[0])
	if err != nil {
		return fmt.Errorf("reading the management VMs: %w", err)
	}
	// The members the running cluster has are the saved count, which the request counted too.
	known := s.NodeCount()
	if was != nil {
		known = was.NodeCount()
	}
	placed := Placement(vms, members, known)
	if err = a.recheckRules(ctx, t, s, was, vms, members, unreadable, placed); err != nil {
		return err
	}
	if err = a.recheckEtcd(ctx, j, s, was, placed); err != nil {
		return err
	}
	if len(members) > 0 {
		if gone := slices.DeleteFunc(slices.Clone(s.Nodes), func(n string) bool { return slices.Contains(members, n) }); len(gone) > 0 {
			return fmt.Errorf("node %s is no longer in the Proxmox VE cluster. Choose the node that replaces it", gone[0])
		}
		if err = a.forgetGone(ctx, j, env, members, vms, placed, count); err != nil {
			return err
		}
	}
	return a.checkMover(ctx, j, t, s, vms, placed)
}

// recheckEtcd asks the rule the request met again, with etcd read afresh, before anything is
// removed: a member may have failed or the dead node come back since the request was accepted.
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

// recheckRules asks the rules the request met again, from fresh reads and through the functions the
// request used: the member rule, the host that is offline and the right to migrate.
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

// forgetGone takes the state's entries on nodes that are not members out of it. A VM that Proxmox
// VE lists on a member is kept, since it lives there.
func (a *Appliance) forgetGone(ctx context.Context, j *Job, env, members []string, vms []pve.Member, placed []string, count bool) error { //nolint:revive // count picks which rule applies, not a mode of one
	pulled, err := a.read(ctx, env, "state", "pull")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(pulled)) == "" {
		return nil
	}
	gone, err := goneEntries(pulled, members, vms)
	if err != nil {
		return err
	}
	if missing := countNode(placed, ""); count && len(gone) > 0 && 2*missing >= len(placed) {
		return errors.New("etcd has lost its majority. Recreate the management cluster from a snapshot")
	}
	if len(gone) == 0 {
		return nil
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
			gone = append(gone, goneEntry{addr, node, in.Attributes.VMID})
		}
	}
	return gone, nil
}

// foreignDisk tells whether a disk of VM id is a volume's, as the CSI plugin names its disks, and
// not the VM's own.
func foreignDisk(volume string, id int) bool {
	return !strings.Contains(volume, fmt.Sprintf("vm-%d-disk-", id)) && !strings.Contains(volume, fmt.Sprintf("vm-%d-cloudinit", id))
}

// checkMover refuses a move of a member that carries a disk of a volume on node-local storage:
// the migration would take the disk away from its zone.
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
			return fmt.Errorf("%s holds a volume's disk. Try again when the backup is done", MemberName(m.member))
		}
	}
	j.Add(fmt.Sprintf("Moving %s to %s while it runs", MemberName(m.member), m.to))
	return nil
}
