package provisioner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luthermonson/go-proxmox"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// volumeOwnerTags are the tags of a cluster's volume owner VM.
const volumeOwnerTags = "kubehenge;volumes"

// Settings are the Proxmox VE objects every cluster's share, created with the management cluster.
type Settings struct {
	// Group is the clusters' group: rights on the workload storages and the nodes.
	Group string
	// Role is given to each cluster's user on its own pool: VM.Audit for the cloud controller
	// manager, VM.Config.Disk for the CSI plugin.
	Role string
	// DatastoreRole is given to the user of a cluster that holds Datastore.Allocate on its storage,
	// there. It carries the group's privileges on the storage too, which it replaces.
	DatastoreRole string
	// SysAuditGroup holds Sys.Audit on /, unpropagated. The user of a cluster whose cloud
	// controller manager labels nodes with their HA groups joins it. Proxmox VE lets only
	// Permissions.Modify on / grant anything on /, which would let the controller grant itself every
	// privilege, so a cluster gets it through the group rather than an ACL of its own.
	SysAuditGroup string
	// Node, when set, is where volume owner VMs are created. Otherwise the first online node.
	Node string
	// Region names the Proxmox VE cluster to the clusters (topology.kubernetes.io/region);
	// empty means the Proxmox VE cluster's name, or the node's when it is not clustered.
	Region string
}

// Credentials are what a cluster's cloud controller manager and CSI plugin sign in with, and what
// the controller has to keep between reconciles: Proxmox VE shows a token's secret only once, and
// lists a new VM only seconds after creating it, so neither can be looked up again reliably.
type Credentials struct {
	TokenID     string
	TokenSecret string
	// VolumeOwner is the VMID that owns the cluster's volumes, last seen on VolumeOwnerNode. It
	// moves to the node of a volume on node-local storage to delete it.
	VolumeOwner     int
	VolumeOwnerNode string
	Region          string
}

// Proxmox creates and removes a cluster's Proxmox VE objects through the API.
type Proxmox struct {
	Client *proxmox.Client
	// Accounts signs in as a cluster's user, which creates its own token.
	Accounts *pve.Accounts
	Settings Settings
	// ProbeTTL is how long a node's answer to the status call is trusted, so that the many reads of
	// the online nodes in one reconcile cost one call per node. Zero asks at every read.
	ProbeTTL time.Duration
	// ProbeTimeout bounds the status call to one node, nodeProbeTimeout where zero.
	ProbeTimeout time.Duration
	// Now is the clock, time.Now unless a test sets it.
	Now func() time.Time
	// Connect signs in with a token, user@realm!name=secret. Without it a cluster's stored secret is
	// not tested against Proxmox VE.
	Connect func(token string) (*proxmox.Client, error)

	// region is the Proxmox VE cluster's name once read. It does not change while the controller
	// runs.
	mu     sync.Mutex
	region string
	// probes are the last answer of each node's own status, kept for ProbeTTL.
	probes map[string]nodeProbe
	// siteCache keeps where each template's disks are, so a look at the templates reads one
	// configuration per new template.
	siteCache templates.SiteCache
	// mtus are the VMs' interface sizes as read, by VMID.
	mtus map[int64]vmMTU
	// versions are the nodes' Proxmox VE versions as read.
	versions versionCache
	// faults are the online nodes the last OnlineNodes left out because their status did not answer.
	faults []NodeFault
	// newHolders are the holder VMs created lately, by pool, which Proxmox VE may not list yet.
	newHolders map[string][]holderVM
}

// Access is what a cluster's user holds beyond its own pool and its group's rights.
type Access struct {
	// DatastoreAllocate are the storages the user holds Settings.DatastoreRole on.
	DatastoreAllocate []string
	// SysAudit puts the user in Settings.SysAuditGroup, for Sys.Audit on /.
	SysAudit bool
}

// Ensure creates whatever of the cluster's objects is missing, and gives its user access and no
// more. held is what an earlier call returned, as far as it was kept. record keeps a chosen VMID
// before the VM is created, so that a failure after creating it never leads to a second one.
func (p *Proxmox) Ensure(ctx context.Context, n Names, access Access, held Credentials, record func(Credentials) error) (Credentials, error) {
	if held.VolumeOwner == 0 {
		// The volume owner VM is the first VM Kubehenge creates for the cluster, with these tags.
		if err := templates.CheckTags(ctx, p.Client, append(strings.Split(volumeOwnerTags, ";"), volumeCopiesTag)); err != nil {
			return held, fmt.Errorf("creating the volume owner VM: %w", err)
		}
	}
	members, err := p.ensurePool(ctx, n.Pool)
	if err != nil {
		return held, err
	}
	c, err := p.keepUser(ctx, n, access, held, record)
	if err != nil {
		return c, err
	}
	if err = p.ensureGrant(ctx, n, access); err != nil {
		return c, err
	}
	if c, err = p.ensureVolumeOwner(ctx, n, c, members, record); err != nil {
		return c, err
	}
	// A region once recorded is kept: a host that joins a cluster later is named differently, but
	// the nodes and volumes made earlier carry the old one. --region still overrides.
	if c.Region == "" || p.Settings.Region != "" {
		if c.Region, err = p.clusterRegion(ctx); err != nil {
			return c, err
		}
	}
	return c, nil
}

// Remove deletes the cluster's objects. The cluster's own VMs must be gone first: the pool is
// removed only when empty, and the volume owner and the holder VMs take every volume they own with
// them. held is what was recorded for the cluster, as far as it still exists. storages are the
// cluster's: its storage variable and those of its extra StorageClasses.
//
// A shared storage that is active on no node stops the removal before anything is destroyed, with
// a *StorageInactiveError, since the volumes there would be unowned once it returns. With force
// set, and for a storage Proxmox VE no longer has, the removal goes on and the volumes left behind
// are returned, each named with its owner VM.
func (p *Proxmox) Remove(ctx context.Context, n Names, held Credentials, storages []string, force bool) ([]string, error) {
	members, found, err := p.poolMembers(ctx, n.Pool)
	if err != nil {
		return nil, err
	}
	owners, err := p.volumeOwners(ctx, n, held, members)
	if err != nil {
		return nil, err
	}
	// Read before the holders go: their configuration names storages that the owner's may not.
	used, err := p.usedStorages(ctx, n, storages, owners)
	if err != nil {
		return nil, err
	}
	left, err := p.unreachableStorages(ctx, used, owners, force)
	if err != nil {
		return nil, err
	}
	if err = p.removeVolumeHolders(ctx, n); err != nil {
		return nil, err
	}
	kept := false
	for vmid, created := range owners {
		skipped, err := p.removeVolumeOwner(ctx, vmid, created, used, force)
		if err != nil {
			return nil, err
		}
		left = append(left, skipped...)
		kept = kept || len(skipped) > 0
	}
	// Deleting the user takes its token and ACLs with it.
	if err := p.Client.Delete(ctx, "/access/users/"+url.PathEscape(n.User), nil); err != nil && !isMissing(err) {
		return nil, fmt.Errorf("deleting user %s: %w", n.User, err)
	}
	// A kept owner VM is still in the pool.
	if !found || kept {
		return left, nil
	}
	if err := p.Client.Delete(ctx, "/pools?"+url.Values{"poolid": {n.Pool}}.Encode(), nil); err != nil && !isMissing(err) {
		return nil, fmt.Errorf("deleting pool %s: %w", n.Pool, err)
	}
	return left, nil
}

// StorageInactiveError is a removal that waits for a shared storage to be active on some node.
type StorageInactiveError struct{ Storage string }

func (e *StorageInactiveError) Error() string {
	return fmt.Sprintf("storage %s is not active on any node, the delete waits for it", e.Storage)
}

// MoveVolumeOwner migrates a volume owner VM to another node. It is never started and holds no
// disks, so only its configuration moves.
func (p *Proxmox) MoveVolumeOwner(ctx context.Context, vmid int, from, to string) error {
	var upid string
	if err := p.Client.Post(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/migrate", from, vmid), map[string]any{"target": to}, &upid); err != nil {
		return fmt.Errorf("starting the migration: %w", err)
	}
	if err := p.waitTask(ctx, from, upid, moveTaskTimeout); err != nil {
		return fmt.Errorf("migrating: %w", err)
	}
	return nil
}

// Protect turns on the protection flag of a VM. Proxmox VE then refuses to destroy the VM, or to
// delete a disk of it. Setting and clearing the flag need VM.Config.Options on the VM.
func (p *Proxmox) Protect(ctx context.Context, node string, vmid int) error {
	return p.setProtection(ctx, node, vmid, 1)
}

// Unprotect turns the protection flag of a VM off.
func (p *Proxmox) Unprotect(ctx context.Context, node string, vmid int) error {
	return p.setProtection(ctx, node, vmid, 0)
}

// unreachableStorages looks at each used storage that holds volumes of the owner VMs, before
// anything is destroyed. A shared one that no node has enabled and active is waited for, unless
// force is set. Both that and one Proxmox VE no longer has are returned as left behind. A node-local
// storage inactive on a node is skipped by the sweep, as it may be active on the others.
func (p *Proxmox) unreachableStorages(ctx context.Context, used []string, owners map[int]string, force bool) ([]string, error) { //nolint:revive // force is the caller's choice to go on
	if len(owners) == 0 || len(used) == 0 {
		return nil, nil
	}
	all, err := storages(ctx, p.Client)
	if err != nil {
		return nil, err
	}
	var nodes []pveNode
	if err = p.Client.Get(ctx, "/nodes", &nodes); err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}
	states := map[string]map[string]nodeStorage{}
	var left []string
	for _, name := range used {
		if i := slices.IndexFunc(all, func(s storageConfig) bool { return s.Storage == name }); i >= 0 {
			inactive, err := p.sharedInactive(ctx, nodes, &all[i], states)
			if err != nil {
				return nil, err
			}
			if !inactive {
				continue
			}
			if !force {
				return nil, &StorageInactiveError{Storage: name}
			}
		}
		for _, vmid := range slices.Sorted(maps.Keys(owners)) {
			left = append(left, fmt.Sprintf("the volumes of volume owner VM %d on storage %s", vmid, name))
		}
	}
	return left, nil
}

// sharedInactive reports whether a shared storage is enabled and active on no node that may have it.
func (p *Proxmox) sharedInactive(ctx context.Context, nodes []pveNode, s *storageConfig, states map[string]map[string]nodeStorage) (bool, error) {
	if s.Shared == 0 {
		return false, nil
	}
	for _, node := range nodes {
		if node.Status != nodeOnline || s.Nodes != "" && !slices.Contains(strings.Split(s.Nodes, ","), node.Node) {
			continue
		}
		if _, read := states[node.Node]; !read {
			list, listErr := p.nodeStorages(ctx, node.Node)
			if listErr != nil {
				return false, listErr
			}
			states[node.Node] = list
		}
		if st := states[node.Node][s.Storage]; bool(st.Active) && bool(st.Enabled) {
			return false, nil
		}
	}
	return true, nil
}

// volumeOwners finds the cluster's volume owner VMs, by VMID with the node each was created on.
// Proxmox VE lists a new VM in its pool only seconds after creating it, so a cluster removed
// straight after creation is found by its recorded VMID.
func (p *Proxmox) volumeOwners(ctx context.Context, n Names, held Credentials, members []poolMember) (map[int]string, error) {
	owners := map[int]string{}
	for _, m := range members {
		if m.Type == qemuType && m.Name == n.VolumeOwner {
			owners[m.VMID] = m.Node
		}
	}
	if _, listed := owners[held.VolumeOwner]; held.VolumeOwner == 0 || listed {
		return owners, nil
	}
	found, err := p.isVolumeOwner(ctx, n, held.VolumeOwner, held.VolumeOwnerNode, nil)
	if err != nil {
		return nil, err
	}
	if found.ours {
		owners[held.VolumeOwner] = found.node
	}
	return owners, nil
}

// goneOwnerNode turns a failed call to the owner VM's node into an error that names the fix when
// the cluster no longer lists that node. It reads the cluster's nodes only after a failure.
func (p *Proxmox) goneOwnerNode(ctx context.Context, node string, vmid int, cause error) error {
	removed, err := removedNodes(ctx, p.Client, map[int64]pveGuest{int64(vmid): {Node: node}})
	if err != nil || !removed[node] {
		return cause
	}
	return fmt.Errorf("volume owner VM %d is on node %s, which was removed from the Proxmox VE cluster. Move its configuration to a live node: mv /etc/pve/nodes/%s/qemu-server/%d.conf /etc/pve/nodes/<node>/qemu-server/: %w", vmid, node, node, vmid, cause)
}

// removeVolumeOwner destroys a volume owner VM with every volume it owns. When the sweep could not
// check a storage, the VM stays, protected again, and what it holds is returned as left behind.
func (p *Proxmox) removeVolumeOwner(ctx context.Context, vmid int, created string, used []string, force bool) ([]string, error) {
	// Protection also blocks deleting the unused disks that removing the local volumes goes through.
	node, err := locate(ctx, p.Client, vmid, created)
	if err != nil {
		return nil, err
	}
	if err = p.Unprotect(ctx, node, vmid); err != nil {
		return nil, p.goneOwnerNode(ctx, node, vmid, err)
	}
	skipped, err := p.removeLocalVolumes(ctx, vmid, created, node, used, force)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		return skipped, p.Protect(ctx, node, vmid)
	}
	if node, err = locate(ctx, p.Client, vmid, created); err != nil {
		return nil, err
	}
	if err := p.destroyVM(ctx, node, vmid); err != nil {
		return nil, p.goneOwnerNode(ctx, node, vmid, fmt.Errorf("deleting volume owner VM %d: %w", vmid, err))
	}
	return nil, nil
}

// destroyVM destroys a VM and its disks, searching the storages for disks its config does not list.
// That search fails on one broken storage, so a failed destroy is retried once without it.
func (p *Proxmox) destroyVM(ctx context.Context, node string, vmid int) error {
	err := p.destroyWith(ctx, node, vmid, "purge=1&destroy-unreferenced-disks=1")
	if err == nil || isMissing(err) || ctx.Err() != nil {
		return err
	}
	ctrl.LoggerFrom(ctx).Info("destroying the VM failed, retrying without the search for unreferenced disks, which may leave some of its ID", "vmid", vmid, "error", err.Error())
	return p.destroyWith(ctx, node, vmid, "purge=1")
}

func (p *Proxmox) destroyWith(ctx context.Context, node string, vmid int, query string) error {
	var upid string
	if err := p.Client.Delete(ctx, fmt.Sprintf("/nodes/%s/qemu/%d?%s", url.PathEscape(node), vmid, query), &upid); err != nil {
		return fmt.Errorf("on node %s: %w", node, err)
	}
	return p.waitTask(ctx, node, upid, deleteTaskTimeout)
}

// nodeOnline is the status /nodes gives a node that is up.
const nodeOnline = "online"

const (
	// qemuType is the type Proxmox VE lists a VM by, in a pool or the cluster's resources.
	qemuType = "qemu"
	// vmidParam names a VM's VMID in Proxmox VE's API.
	vmidParam = "vmid"
)

// pveNode is a node as /nodes lists it.
type pveNode struct {
	Node   string `json:"node"`
	Status string `json:"status"`
	// Mem and MaxMem are the memory in use and the total, in bytes, of an online node.
	Mem    int64 `json:"mem"`
	MaxMem int64 `json:"maxmem"`
}

// removeLocalVolumes deletes the owner VM's volumes on node-local storages. Destroying the VM
// deletes those on shared storage and on its own node, but not those on other nodes.
//
// Only the storages the cluster used (used) are looked at, and on each only the nodes where it is
// defined, enabled and active. An offline node blocks only when it carries one of them, because
// its volumes are then deleted once it is online. A shared storage is the same on every node, so
// it is listed on one.
//
// A node-local storage that is inactive on the owner's node (ownerNode), or on an offline node
// when force is set, is not swept. It is returned as left behind.
func (p *Proxmox) removeLocalVolumes(ctx context.Context, vmid int, created, ownerNode string, used []string, force bool) ([]string, error) {
	if len(used) == 0 {
		return nil, nil
	}
	all, err := storages(ctx, p.Client)
	if err != nil {
		return nil, err
	}
	var wanted []storageConfig
	for _, s := range all {
		if slices.Contains(used, s.Storage) && slices.Contains(strings.Split(s.Content, ","), "images") {
			wanted = append(wanted, s)
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	var nodes []pveNode
	if err = p.Client.Get(ctx, "/nodes", &nodes); err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}
	slices.SortFunc(nodes, func(a, b pveNode) int { return strings.Compare(a.Node, b.Node) })
	sweep := &volumeSweep{
		p: p, nodes: nodes, ownerNode: ownerNode, force: force, states: map[string]map[string]nodeStorage{},
		owner: &ownerVM{pve: p.Client, mover: p, vmid: vmid, created: created, discardUnused: true, unprotected: true},
	}
	for _, s := range wanted {
		if err = sweep.storage(ctx, s); err != nil {
			return nil, err
		}
	}
	return sweep.skipped, nil
}

// volumesHeldError is a removal that cannot delete an owner VM's volumes on a node that is not online.
type volumesHeldError struct {
	vmid int
	node string
	msg  string
}

func (e *volumesHeldError) Error() string { return e.msg }

// volumeSweep deletes an owner VM's volumes storage by storage, asking each node for its storages
// once.
type volumeSweep struct {
	p      *Proxmox
	owner  *ownerVM
	nodes  []pveNode
	states map[string]map[string]nodeStorage
	// ownerNode is where the owner VM is, force lets an offline node be skipped, and skipped is what
	// was not swept.
	ownerNode string
	force     bool
	skipped   []string
}

func (v *volumeSweep) skip(s storageConfig, node string) {
	v.skipped = append(v.skipped, fmt.Sprintf("the volumes of volume owner VM %d on storage %s of node %s", v.owner.vmid, s.Storage, node))
}

// storage deletes the owner's volumes on one storage, node by node.
func (v *volumeSweep) storage(ctx context.Context, s storageConfig) error {
	for _, node := range v.nodes {
		if s.Nodes != "" && !slices.Contains(strings.Split(s.Nodes, ","), node.Node) {
			continue
		}
		done, err := v.onNode(ctx, s, node)
		if err != nil || done {
			return err
		}
	}
	return nil
}

// onNode deletes the owner's volumes on one node's storage. It tells whether a shared storage is
// done, since it is the same on every node.
func (v *volumeSweep) onNode(ctx context.Context, s storageConfig, node pveNode) (bool, error) {
	// A node that has left the Proxmox VE cluster is no longer listed. One that is listed may come
	// back with the volumes.
	if node.Status != nodeOnline {
		return false, v.offline(s, node)
	}
	st, listed, err := v.state(ctx, node.Node, s.Storage)
	if err != nil {
		return false, err
	}
	if listed && bool(st.Enabled) && !bool(st.Active) && s.Shared == 0 && node.Node != v.ownerNode {
		// Its volumes are deleted once the storage is active, as with an offline node.
		return false, v.inactive(s, node.Node)
	}
	if !bool(st.Active) || !bool(st.Enabled) {
		v.skipOwnerNode(s, node.Node)
		return false, nil
	}
	if err = v.p.removeVolumesOn(ctx, v.owner, node, s.Storage); err != nil {
		return false, err
	}
	return s.Shared != 0, nil
}

// skipOwnerNode reports a node-local storage that is not usable on the owner VM's node. On another
// node it may only be unused, as the cluster's volumes are mostly with the owner.
func (v *volumeSweep) skipOwnerNode(s storageConfig, node string) {
	if s.Shared == 0 && node == v.ownerNode {
		v.skip(s, node)
	}
}

// offline handles a node that is listed but not online: a shared storage is read on another node, a
// node-local one blocks the delete unless force is set, which reports it instead.
func (v *volumeSweep) offline(s storageConfig, node pveNode) error {
	switch {
	case s.Shared != 0:
	case v.force:
		v.skip(s, node.Node)
	default:
		return &volumesHeldError{vmid: v.owner.vmid, node: node.Node, msg: fmt.Sprintf("node %s is %s and holds storage %s of this cluster: the volumes of owner VM %d on it are deleted once the node is online", node.Node, node.Status, s.Storage, v.owner.vmid)}
	}
	return nil
}

// inactive handles a node-local storage that an online node lists as enabled but not active: it
// blocks the delete unless force is set, which reports it instead.
func (v *volumeSweep) inactive(s storageConfig, node string) error {
	if !v.force {
		return fmt.Errorf("storage %s of this cluster is not active on node %s: the volumes of owner VM %d on it are deleted once it is active", s.Storage, node, v.owner.vmid)
	}
	v.skip(s, node)
	return nil
}

// state is what a node reports of the storage, and whether it lists it.
func (v *volumeSweep) state(ctx context.Context, node, storage string) (nodeStorage, bool, error) {
	if _, read := v.states[node]; !read {
		states, err := v.p.nodeStorages(ctx, node)
		if err != nil {
			return nodeStorage{}, false, err
		}
		v.states[node] = states
	}
	st, listed := v.states[node][storage]
	return st, listed, nil
}

// nodeStorage is a storage as /nodes/{node}/storage reports it on one node.
type nodeStorage struct {
	Storage string  `json:"storage"`
	Active  pveFlag `json:"active"`
	Enabled pveFlag `json:"enabled"`
}

// nodeStorages are the storages a node reports, by name.
func (p *Proxmox) nodeStorages(ctx context.Context, node string) (map[string]nodeStorage, error) {
	var list []nodeStorage
	if err := p.Client.Get(ctx, "/nodes/"+url.PathEscape(node)+"/storage", &list); err != nil {
		return nil, fmt.Errorf("listing the storages of node %s: %w", node, err)
	}
	byName := make(map[string]nodeStorage, len(list))
	for _, s := range list {
		byName[s.Storage] = s
	}
	return byName, nil
}

// usedStorages are the storages the cluster's volumes can be on: the given ones and those
// named by the disks of its volume owner and holder VMs.
func (p *Proxmox) usedStorages(ctx context.Context, n Names, storages []string, owners map[int]string) ([]string, error) {
	used := map[string]bool{}
	for _, s := range storages {
		used[s] = true
	}
	vms := make([]holderVM, 0, len(owners))
	for vmid, node := range owners {
		vms = append(vms, holderVM{vmid: vmid, node: node})
	}
	holders, err := p.volumeHolders(ctx, n)
	if err != nil {
		return nil, err
	}
	for _, vm := range append(vms, holders...) {
		var config map[string]any
		err = p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(vm.node), vm.vmid), &config)
		if isMissing(err) {
			continue
		}
		if _, owner := owners[vm.vmid]; owner && err != nil {
			return nil, p.goneOwnerNode(ctx, vm.node, vm.vmid, fmt.Errorf("reading VM %d: %w", vm.vmid, err))
		}
		if err != nil {
			return nil, fmt.Errorf("reading VM %d: %w", vm.vmid, err)
		}
		for k, v := range config {
			if !isDiskKey(k) {
				continue
			}
			if storage, _, ok := strings.Cut(fmt.Sprint(v), ":"); ok && storage != "" {
				used[storage] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(used)), nil
}

// removeVolumesOn deletes the owner VM's volumes on one node's storage.
func (p *Proxmox) removeVolumesOn(ctx context.Context, owner *ownerVM, node pveNode, storage string) error {
	var content []struct {
		VolID string `json:"volid"`
	}
	query := url.Values{"content": {"images"}, vmidParam: {strconv.Itoa(owner.vmid)}}
	path := fmt.Sprintf("/nodes/%s/storage/%s/content?%s", node.Node, storage, query.Encode())
	if err := p.Client.Get(ctx, path, &content); err != nil {
		return fmt.Errorf("listing volumes of owner VM %d on node %s storage %s: %w", owner.vmid, node.Node, storage, err)
	}
	for _, c := range content {
		if err := owner.deleteVolume(ctx, volume{node: node.Node, storage: storage, volid: c.VolID, owner: owner.vmid}); err != nil {
			return err
		}
	}
	return nil
}

type poolMember struct {
	Type string `json:"type"`
	VMID int    `json:"vmid"`
	Name string `json:"name"`
	Node string `json:"node"`
	Tags string `json:"tags"`
}

// poolMembers lists a pool's VMs, and whether the pool exists.
func (p *Proxmox) poolMembers(ctx context.Context, pool string) ([]poolMember, bool, error) {
	info, err := p.poolDetails(ctx, pool)
	return info.Members, info.Found, err
}

// poolInfo is a pool as Proxmox VE lists it.
type poolInfo struct {
	Comment string       `json:"comment"`
	Members []poolMember `json:"members"`
	// Found is false for a pool that does not exist.
	Found bool `json:"-"`
}

// poolDetails reads a pool's VMs and its comment.
func (p *Proxmox) poolDetails(ctx context.Context, pool string) (poolInfo, error) {
	var pools []poolInfo
	err := p.Client.Get(ctx, "/pools?"+url.Values{"poolid": {pool}}.Encode(), &pools)
	if isMissing(err) {
		return poolInfo{}, nil
	}
	if err != nil {
		return poolInfo{}, fmt.Errorf("reading pool %s: %w", pool, err)
	}
	if len(pools) == 0 {
		return poolInfo{}, nil
	}
	pools[0].Found = true
	return pools[0], nil
}

// poolComment marks a pool as one Kubehenge made for a cluster.
const poolComment = "Kubernetes cluster created by Kubehenge"

// ensurePool creates the cluster's pool if it is missing, and returns its members.
func (p *Proxmox) ensurePool(ctx context.Context, pool string) ([]poolMember, error) {
	info, err := p.poolDetails(ctx, pool)
	if err != nil {
		return nil, err
	}
	if info.Found {
		// A pool Kubehenge made carries its comment. Another with VMs in it would make those VMs
		// part of the cluster, to be deleted with it.
		if info.Comment != poolComment && slices.ContainsFunc(info.Members, func(m poolMember) bool { return m.Type == qemuType || m.Type == "lxc" }) {
			return nil, fmt.Errorf("pool %s already exists with %d guest(s) that Kubehenge did not create. Use another cluster name or move the guests out of the pool", pool, len(info.Members))
		}
		return info.Members, nil
	}
	err = p.Client.Post(ctx, "/pools", map[string]any{"poolid": pool, "comment": poolComment}, nil)
	if err != nil && !isExisting(err) {
		return nil, fmt.Errorf("creating pool %s: %w", pool, err)
	}
	return nil, nil
}

type tokenReplacedKey struct{}

type tokenRemakeRefusedKey struct{}

// withTokenRemakeRefused returns a context in which Ensure sets the text when it left a refused
// token as it is because replacing it would drop what an administrator added to its user.
func withTokenRemakeRefused(ctx context.Context) (context.Context, *string) {
	text := new(string)
	return context.WithValue(ctx, tokenRemakeRefusedKey{}, text), text
}

// withTokenReplaced returns a context in which Ensure sets the flag when it made a new token for a
// user whose secret was not held.
func withTokenReplaced(ctx context.Context) (context.Context, *bool) {
	flag := new(bool)
	return context.WithValue(ctx, tokenReplacedKey{}, flag), flag
}

// keepUser ensures the cluster's user and its token, and keeps the token at once: Proxmox VE shows
// a token's secret only when creating it, and a failure later in the reconcile then costs no new
// token each retry.
func (p *Proxmox) keepUser(ctx context.Context, n Names, access Access, c Credentials, record func(Credentials) error) (Credentials, error) {
	secret, replaced, err := p.ensureUser(ctx, n, access, c.TokenSecret)
	if err != nil {
		return c, err
	}
	if flag, ok := ctx.Value(tokenReplacedKey{}).(*bool); ok && replaced {
		*flag = true
	}
	c.TokenID = n.TokenID()
	if secret == c.TokenSecret {
		return c, nil
	}
	c.TokenSecret = secret
	return c, record(c)
}

// ensureUser keeps the cluster's user with its token, in the clusters' group and in the group
// holding Sys.Audit on / exactly while access asks for that, and returns the token's secret. A user
// whose token is gone, or whose secret is not known, is made again with a new token, as only the
// user itself may make one (createUser). Proxmox VE shows the token a user of the clusters' group.
// Of one that does not exist it says "no such user", and one of the same name outside the group it
// refuses to show, whose creation then fails rather than take it over. replaced is whether it
// deleted a user to make its token again.
func (p *Proxmox) ensureUser(ctx context.Context, n Names, access Access, secret string) (string, bool, error) {
	if access.SysAudit && p.Settings.SysAuditGroup == "" {
		return "", false, fmt.Errorf("giving %s Sys.Audit on /: the controller has no group for it", n.User)
	}
	replaced := false
	var user pveUser
	path := "/access/users/" + url.PathEscape(n.User)
	err := p.Client.Get(ctx, path, &user)
	switch {
	case err == nil:
		kept, remake, existErr := p.existingUser(ctx, n, access, path, &user, secret)
		if existErr != nil || !remake {
			return kept, false, existErr
		}
		replaced = true
	case !isMissing(err) && !proxmox.IsNotAuthorized(err):
		return "", false, fmt.Errorf("reading user %s: %w", n.User, err)
	}
	created, err := p.createUser(ctx, n, access)
	return created, replaced, err
}

// existingUser returns the secret to use, and whether the user was deleted to make its token
// again, which takes its token, groups and ACLs with it. The grant that follows gives the new one
// Kubehenge's again. Anything an administrator added the controller could not give back, so such a
// user is left as it is: for a refused token that is reported and the old credentials stay, for a
// missing one it is an error.
func (p *Proxmox) existingUser(ctx context.Context, n Names, access Access, path string, user *pveUser, secret string) (string, bool, error) {
	kept, refused, err := p.userKept(ctx, n, secret, user)
	if err != nil {
		return "", false, err
	}
	if kept {
		return secret, false, p.ensureSysAudit(ctx, n, access, user.Groups)
	}
	extra, err := p.heldBeyond(ctx, n, access)
	if err != nil {
		return "", false, err
	}
	if len(extra) > 0 {
		held := heldError(n, extra)
		if !refused {
			return "", false, held
		}
		if text, ok := ctx.Value(tokenRemakeRefusedKey{}).(*string); ok {
			*text = held.Error()
		}
		return secret, false, p.ensureSysAudit(ctx, n, access, user.Groups)
	}
	if err := p.Client.Delete(ctx, path, nil); err != nil && !isMissing(err) {
		return "", false, fmt.Errorf("replacing user %s for a new token: %w", n.User, err)
	}
	return "", true, nil
}

// userKept tells whether the existing user is kept as it is, and whether it is so although its token
// is refused. A disabled or expired user is an administrator's choice, never deleted and made again.
func (p *Proxmox) userKept(ctx context.Context, n Names, secret string, user *pveUser) (bool, bool, error) {
	if !userUsable(user, p.now()) {
		if secret == "" {
			return false, false, fmt.Errorf("user %s is disabled or has expired and no secret is held for its token. Enable the user, or delete it for Kubehenge to make it again", n.User)
		}
		return true, false, nil
	}
	kept, err := p.tokenKept(ctx, n, secret)
	if err != nil || !kept {
		return false, false, err
	}
	refused, err := p.secretRefused(ctx, n, secret, user)
	return !refused, refused, err
}

func heldError(n Names, extra []string) error {
	return fmt.Errorf("token %s needs replacing with its user, which would drop what Kubehenge did not give it: %s. "+
		"Take that from the user, or delete the user for Kubehenge to make it again", n.TokenID(), strings.Join(extra, ", "))
}

// pveUser is the part of a user's record that the token checks read. A missing enable is enabled.
type pveUser struct {
	Groups  []string    `json:"groups"`
	Enable  *pveFlag    `json:"enable"`
	Expire  json.Number `json:"expire"`
	Comment string      `json:"comment"`
	Email   string      `json:"email"`
	First   string      `json:"firstname"`
}

// userUsable is whether a user is enabled and has not expired.
func userUsable(user *pveUser, now time.Time) bool {
	if user.Enable != nil && !*user.Enable {
		return false
	}
	expire, err := user.Expire.Int64()
	return err != nil || expire <= 0 || expire > now.Unix()
}

// tokenRepairInterval is the least time between two replacements of a token Proxmox VE refuses. The
// time the token was made is kept in its user's comment, which survives a restart.
const tokenRepairInterval = time.Hour

const stampMarker = "; token made "

// tokenMadeAt reads when a user's token was made from its comment.
func tokenMadeAt(comment string) (time.Time, bool) {
	_, stamp, found := strings.Cut(comment, stampMarker)
	if !found {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, stamp)
	return at, err == nil
}

// secretRefused tells whether Proxmox VE answers 401 to the stored secret of a token that exists,
// whose user is enabled and has not expired: one regenerated by hand, which nothing but a new token
// mends. A disabled user or an expired token is an administrator's choice and is left alone. So is a
// token made within tokenRepairInterval, and any answer but a 401.
func (p *Proxmox) secretRefused(ctx context.Context, n Names, secret string, user *pveUser) (bool, error) {
	if p.Connect == nil || secret == "" {
		return false, nil
	}
	if !userUsable(user, p.now()) {
		return false, nil
	}
	if made, ok := tokenMadeAt(user.Comment); ok && p.now().Sub(made) < tokenRepairInterval {
		return false, nil
	}
	c, err := p.Connect(n.TokenID() + "=" + secret)
	if err != nil {
		return false, fmt.Errorf("signing in with token %s: %w", n.TokenID(), err)
	}
	var version map[string]any
	return pve.Unauthenticated(c.Get(ctx, "/version", &version)), nil
}

// heldBeyond lists what an administrator gave the user that Kubehenge does not: groups, ACLs of the
// user and of its tokens, a future expiry, an email or first name, and other tokens. It reads them
// fresh, as ensureGrant leaves them alone and deleting the user would drop them.
func (p *Proxmox) heldBeyond(ctx context.Context, n Names, access Access) ([]string, error) {
	var user pveUser
	if err := p.Client.Get(ctx, "/access/users/"+url.PathEscape(n.User), &user); err != nil {
		return nil, fmt.Errorf("reading user %s: %w", n.User, err)
	}
	var tokens []struct {
		ID string `json:"tokenid"`
	}
	if err := p.Client.Get(ctx, "/access/users/"+url.PathEscape(n.User)+"/token", &tokens); err != nil {
		return nil, fmt.Errorf("reading the tokens of %s: %w", n.User, err)
	}
	var extra []string
	if expire, err := user.Expire.Int64(); err == nil && expire > 0 {
		extra = append(extra, "an expiry")
	}
	if user.Email != "" || user.First != "" {
		extra = append(extra, "an email or name")
	}
	for _, t := range tokens {
		if t.ID != n.Token {
			extra = append(extra, "token "+t.ID)
		}
	}
	for _, g := range user.Groups {
		if g != p.Settings.Group && g != p.Settings.SysAuditGroup {
			extra = append(extra, "group "+g)
		}
	}
	acls, err := p.aclsHeldBeyond(ctx, n, access)
	return append(extra, acls...), err
}

// aclsHeldBeyond lists the ACLs of the user's, and of its tokens, that the controller can see and
// Kubehenge does not give it.
func (p *Proxmox) aclsHeldBeyond(ctx context.Context, n Names, access Access) ([]string, error) {
	wanted, err := p.wantedGrants(n, access)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Path   string `json:"path"`
		Type   string `json:"type"`
		UGID   string `json:"ugid"`
		RoleID string `json:"roleid"`
	}
	if err := p.Client.Get(ctx, "/access/acl", &entries); err != nil {
		return nil, fmt.Errorf("reading the permissions of %s: %w", n.User, err)
	}
	var extra []string
	for _, e := range entries {
		if _, ours := wanted[e.Path]; e.Type == "user" && e.UGID == n.User && !ours && !strings.HasPrefix(e.Path, storageACLPath) {
			extra = append(extra, e.RoleID+" on "+e.Path)
		}
		if token, isToken := strings.CutPrefix(e.UGID, n.User+"!"); isToken {
			extra = append(extra, e.RoleID+" on "+e.Path+" for token "+token)
		}
	}
	return extra, nil
}

// tokenKept tells whether the cluster's token exists with secret known, has not expired and holds
// its user's privileges. An administrator who sets an expiry or privilege separation on it has it
// made again, which the user's own token creation does without either.
func (p *Proxmox) tokenKept(ctx context.Context, n Names, secret string) (bool, error) {
	if secret == "" {
		return false, nil
	}
	// Proxmox VE writes privsep as 1 or 0 and expire as a Unix time, 0 for never.
	var token struct {
		Expire  json.Number `json:"expire"`
		PrivSep any         `json:"privsep"`
	}
	err := p.Client.Get(ctx, fmt.Sprintf("/access/users/%s/token/%s", url.PathEscape(n.User), n.Token), &token)
	switch {
	case isMissing(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading token %s: %w", n.TokenID(), err)
	}
	if expire, convErr := token.Expire.Int64(); convErr == nil && expire > 0 && expire <= p.now().Unix() {
		return false, nil
	}
	switch separated := token.PrivSep.(type) {
	case bool:
		return !separated, nil
	case float64:
		return separated == 0, nil
	case string:
		return separated != "1" && separated != "true", nil
	}
	return true, nil
}

// createUser creates the cluster's user with a random password, signs in as it and has it create
// its own token, which holds what the user holds. Proxmox VE lets another user create such a token
// only with Permissions.Modify on /, which would let the controller grant itself every privilege.
// The password is kept nowhere, so the user signs in with its token only.
func (p *Proxmox) createUser(ctx context.Context, n Names, access Access) (string, error) {
	groups := p.Settings.Group
	if access.SysAudit {
		groups += "," + p.Settings.SysAuditGroup
	}
	password := rand.Text()
	err := p.Client.Post(ctx, "/access/users", map[string]any{
		"userid":    n.User,
		groupsParam: groups,
		passwordKey: password,
		"comment":   "Kubernetes cluster " + n.Pool + "; signs in with its API token only" + stampMarker + p.now().UTC().Format(time.RFC3339),
	}, nil)
	if err != nil {
		return "", fmt.Errorf("creating user %s: %w", n.User, err)
	}
	secret, err := p.Accounts.CreateOwnToken(ctx, n.User, password, n.Token, "cloud controller manager and CSI plugin")
	if err != nil {
		return "", fmt.Errorf("creating token %s: %w", n.TokenID(), err)
	}
	return secret, nil
}

// groupsParam is Proxmox VE's parameter for a user's groups, a comma-separated list.
const groupsParam = "groups"

// ensureSysAudit adds the user, a member of groups, to the group holding Sys.Audit on / or takes
// it out, as access asks. Proxmox VE replaces a user's groups with those it is given unless told
// to append, so taking one away gives it the others back.
func (p *Proxmox) ensureSysAudit(ctx context.Context, n Names, access Access, groups []string) error {
	group := p.Settings.SysAuditGroup
	if group == "" || slices.Contains(groups, group) == access.SysAudit {
		return nil
	}
	path := "/access/users/" + url.PathEscape(n.User)
	if access.SysAudit {
		if err := p.Client.Put(ctx, path, map[string]any{groupsParam: group, "append": 1}, nil); err != nil {
			return fmt.Errorf("adding %s to group %s: %w", n.User, group, err)
		}
		return nil
	}
	others := slices.DeleteFunc(slices.Clone(groups), func(g string) bool { return g == group })
	if err := p.Client.Put(ctx, path, map[string]any{groupsParam: strings.Join(others, ",")}, nil); err != nil {
		return fmt.Errorf("taking %s out of group %s: %w", n.User, group, err)
	}
	return nil
}

// storageACLPath is where Proxmox VE grants privileges on a storage.
const storageACLPath = "/storage/"

// grant is one role on one path, propagated to the paths below it or not.
type grant struct {
	role      string
	propagate int
}

// wantedGrants are the roles the cluster's user is to hold, by path.
func (p *Proxmox) wantedGrants(n Names, access Access) (map[string]grant, error) {
	wanted := map[string]grant{"/pool/" + n.Pool: {p.Settings.Role, 1}}
	for _, s := range access.DatastoreAllocate {
		if p.Settings.DatastoreRole == "" {
			return nil, fmt.Errorf("granting %s Datastore.Allocate on storage %s: the controller has no role for it", n.User, s)
		}
		// Not propagated: a storage has nothing below it, and Proxmox VE lets a token without
		// Permissions.Modify grant propagated privileges only where it holds them propagated.
		wanted[storageACLPath+s] = grant{p.Settings.DatastoreRole, 0}
	}
	return wanted, nil
}

// ensureGrant gives the cluster's user the clusters' role on its pool, the datastore role on each
// storage of access, and no other role on its pool or any storage. Every reconcile comes through
// here, and each ACL write rewrites the cluster-wide user.cfg, so it writes only what differs.
// Proxmox VE lists the entries on paths the token may change permissions on: the pool, and the
// storages it holds Datastore.Allocate on, the only ones it may grant the datastore role on.
func (p *Proxmox) ensureGrant(ctx context.Context, n Names, access Access) error {
	var entries []struct {
		Path      string `json:"path"`
		Type      string `json:"type"`
		UGID      string `json:"ugid"`
		RoleID    string `json:"roleid"`
		Propagate int    `json:"propagate"`
	}
	wanted, err := p.wantedGrants(n, access)
	if err != nil {
		return err
	}
	if err = p.Client.Get(ctx, "/access/acl", &entries); err != nil {
		return fmt.Errorf("reading the permissions of %s: %w", n.User, err)
	}
	granted := map[string]bool{}
	for _, e := range entries {
		if e.Type != "user" || e.UGID != n.User {
			continue
		}
		want, ours := wanted[e.Path]
		if !ours && !strings.HasPrefix(e.Path, storageACLPath) {
			continue
		}
		if ours && e.RoleID == want.role && e.Propagate == want.propagate {
			granted[e.Path] = true
			continue
		}
		revoke := map[string]any{"path": e.Path, "users": n.User, "roles": e.RoleID, "delete": 1}
		if err := p.Client.Put(ctx, "/access/acl", revoke, nil); err != nil {
			return fmt.Errorf("revoking %s from %s on %s: %w", e.RoleID, n.User, e.Path, err)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(wanted)) {
		if granted[path] {
			continue
		}
		want := wanted[path]
		grant := map[string]any{"path": path, "users": n.User, "roles": want.role, "propagate": want.propagate}
		if err := p.Client.Put(ctx, "/access/acl", grant, nil); err != nil {
			return fmt.Errorf("granting %s %s on %s: %w", n.User, want.role, path, err)
		}
	}
	return nil
}

func (p *Proxmox) ensureVolumeOwner(ctx context.Context, n Names, c Credentials, members []poolMember, record func(Credentials) error) (Credentials, error) {
	if c.VolumeOwner != 0 {
		found, err := p.isVolumeOwner(ctx, n, c.VolumeOwner, c.VolumeOwnerNode, members)
		if err != nil {
			return c, err
		}
		if found.ours || found.misplaced {
			c.VolumeOwnerNode = found.node
			return c, p.keepVolumeOwner(ctx, n, c.VolumeOwner, &found)
		}
	}
	if c.VolumeOwner == 0 {
		// A record that was lost leaves the owner in the pool. Another VM would never own its volumes.
		adopted, err := p.adoptVolumeOwner(ctx, n, c, members, record)
		if err != nil || adopted.VolumeOwner != 0 {
			return adopted, err
		}
	}
	node, err := p.ownerNode(ctx)
	if err != nil {
		return c, err
	}
	// A VMID Proxmox VE offers is not reserved: another cluster's owner, a machine or a template
	// build created at the same moment can take it first, and the create is then refused. A create
	// whose task never started burns its VMID too.
	for attempt := 1; ; attempt++ {
		var upid string
		c, upid, err = p.createVolumeOwner(ctx, n, c, node, record)
		switch {
		case isExisting(err) && attempt < volumeOwnerAttempts:
			continue
		case pve.CreateNeverStarted(err) && attempt < volumeOwnerAttempts:
			ctrl.LoggerFrom(ctx).Info(pve.LockedVMHint(c.VolumeOwner))
			continue
		case err != nil:
			return c, err
		}
		if err := p.waitTask(ctx, node, upid, createTaskTimeout); err != nil {
			return c, fmt.Errorf("creating volume owner VM %d: %w", c.VolumeOwner, err)
		}
		return c, p.describeVolumeOwner(ctx, node, c.VolumeOwner, n, ownerConfig{})
	}
}

const volumeOwnerAttempts = 5

// adoptVolumeOwner records the cluster's volume owner VM found in its pool, the lowest VMID of its
// name, and returns c unchanged when there is none.
func (p *Proxmox) adoptVolumeOwner(ctx context.Context, n Names, c Credentials, members []poolMember, record func(Credentials) error) (Credentials, error) {
	for _, m := range slices.SortedFunc(slices.Values(members), func(a, b poolMember) int { return cmp.Compare(a.VMID, b.VMID) }) {
		if m.Type != qemuType || m.Name != n.VolumeOwner {
			continue
		}
		found, err := p.isVolumeOwner(ctx, n, m.VMID, m.Node, members)
		if err != nil {
			return c, err
		}
		if !found.ours {
			continue
		}
		c.VolumeOwner, c.VolumeOwnerNode = m.VMID, found.node
		if err := record(c); err != nil {
			return c, err
		}
		return c, p.describeVolumeOwner(ctx, found.node, m.VMID, n, found.config)
	}
	return c, nil
}

// createVolumeOwner records the next free VMID as the cluster's volume owner and starts creating
// it on node.
func (p *Proxmox) createVolumeOwner(ctx context.Context, n Names, c Credentials, node string, record func(Credentials) error) (Credentials, string, error) {
	var next string
	if err := p.Client.Get(ctx, "/cluster/nextid", &next); err != nil {
		return c, "", fmt.Errorf("choosing a VMID: %w", err)
	}
	var vmid int
	if _, err := fmt.Sscan(next, &vmid); err != nil {
		return c, "", fmt.Errorf("choosing a VMID: %q: %w", next, err)
	}
	c.VolumeOwner, c.VolumeOwnerNode = vmid, node
	if err := record(c); err != nil {
		return c, "", err
	}
	// Never started and without disks. It exists so that the cluster's volumes have an owner
	// only this cluster's token may configure. Proxmox VE checks every other setting against the
	// VM's own path while creating it, before its pool's rights reach it, so the rest comes after.
	vm := map[string]any{vmidParam: vmid, "name": n.VolumeOwner, "pool": n.Pool}
	var upid string
	if err := p.Client.Post(ctx, fmt.Sprintf("/nodes/%s/qemu", node), vm, &upid); err != nil {
		return c, "", fmt.Errorf("creating volume owner VM %d: %w", vmid, err)
	}
	return c, upid, nil
}

type ownerConfig struct {
	Name        string  `json:"name"`
	Tags        string  `json:"tags"`
	Description string  `json:"description"`
	Protection  pveFlag `json:"protection"`
}

// pveFlag is a flag as Proxmox VE's configuration shows it: 1, "1" or true when on.
type pveFlag bool

// UnmarshalJSON implements json.Unmarshaler.
func (f *pveFlag) UnmarshalJSON(data []byte) error {
	switch strings.Trim(string(data), `"`) {
	case "1", "true":
		*f = true
	default:
		*f = false
	}
	return nil
}

// setProtection writes the protection flag of a VM. A VM that is gone is not an error.
func (p *Proxmox) setProtection(ctx context.Context, node string, vmid, value int) error {
	err := p.Client.Put(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid), map[string]any{"protection": value}, nil)
	if err != nil && !isMissing(err) {
		return fmt.Errorf("setting protection=%d on VM %d: %w", value, vmid, err)
	}
	return nil
}

// isVolumeOwner reports whether VMID vmid is this cluster's volume owner, with the node it is on
// (created while it is not listed yet) and its configuration. The VMID may have been recorded for
// a VM whose creation never happened and since gone to another VM, which the token then cannot
// read or which carries another name. The name alone is not proof: removing the owner deletes
// every volume it owns, so it must also be in the cluster's pool, which only the controller sets.
// members are the pool's members where already listed: a VM among them is in the pool, on the node
// given, which spares listing every VM of the Proxmox VE cluster.
func (p *Proxmox) isVolumeOwner(ctx context.Context, n Names, vmid int, created string, members []poolMember) (ownerFound, error) {
	for _, m := range members {
		if m.Type != qemuType || m.VMID != vmid {
			continue
		}
		found := ownerFound{node: m.Node}
		err := p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", m.Node, vmid), &found.config)
		switch {
		case isMissing(err) || proxmox.IsNotAuthorized(err):
			return found, nil
		case err != nil:
			return found, p.goneOwnerNode(ctx, m.Node, vmid, fmt.Errorf("reading volume owner VM %d: %w", vmid, err))
		}
		found.ours = found.config.Name == n.VolumeOwner
		found.misplaced = !found.ours && ownerTagged(found.config.Tags)
		return found, nil
	}
	vm, listed, err := listedVM(ctx, p.Client, vmid)
	if err != nil {
		return ownerFound{node: created}, err
	}
	found := ownerFound{node: created}
	if listed {
		found.node = vm.Node
	}
	err = p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", found.node, vmid), &found.config)
	switch {
	case isMissing(err) || proxmox.IsNotAuthorized(err):
		return found, nil
	case err != nil:
		return found, p.goneOwnerNode(ctx, found.node, vmid, fmt.Errorf("reading volume owner VM %d: %w", vmid, err))
	case found.config.Name != n.VolumeOwner:
		// In the pool, which only the controller sets.
		found.misplaced = listed && vm.Pool == n.Pool && ownerTagged(found.config.Tags)
		return found, nil
	case !listed:
		return found, fmt.Errorf("volume owner VM %d is not listed yet, so its pool cannot be confirmed", vmid)
	}
	found.ours = vm.Pool == n.Pool
	found.misplaced = !found.ours
	found.repool = !found.ours
	return found, nil
}

// ownerTagged reports whether tags hold every tag of a volume owner VM, which tells it from another
// VM that took the recorded VMID. Another VM in the cluster's pool is a machine, never tagged so.
func ownerTagged(tags string) bool {
	return hasTags(tags, volumeOwnerTags)
}

// hasTags reports whether tags, as Proxmox VE lists them, hold every tag of want.
func hasTags(tags, want string) bool {
	have := strings.FieldsFunc(tags, func(r rune) bool { return r == ';' || r == ',' })
	return !slices.ContainsFunc(strings.Split(want, ";"), func(t string) bool { return !slices.Contains(have, t) })
}

type ownerRestoredKey struct{}

// withOwnerRestored returns a context in which Ensure says what it put back of a volume owner VM
// that was changed by hand.
func withOwnerRestored(ctx context.Context) (context.Context, *string) {
	what := new(string)
	return context.WithValue(ctx, ownerRestoredKey{}, what), what
}

// keepVolumeOwner restores a misplaced owner, then describes it.
func (p *Proxmox) keepVolumeOwner(ctx context.Context, n Names, vmid int, found *ownerFound) error {
	if found.misplaced {
		if err := p.restoreVolumeOwner(ctx, n, vmid, found); err != nil {
			return err
		}
	}
	return p.describeVolumeOwner(ctx, found.node, vmid, n, found.config)
}

// restoreVolumeOwner puts a volume owner VM back to its name and pool. Its volumes belong to the
// VMID, so a new owner would orphan them. A failure is returned and tried again with the next
// reconcile, never answered by creating another owner.
func (p *Proxmox) restoreVolumeOwner(ctx context.Context, n Names, vmid int, found *ownerFound) error {
	var done []string
	if found.config.Name != n.VolumeOwner {
		err := p.Client.Put(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(found.node), vmid), map[string]any{"name": n.VolumeOwner}, nil)
		if err != nil {
			return fmt.Errorf("renaming volume owner VM %d back to %s: %w. Rename it by hand", vmid, n.VolumeOwner, err)
		}
		done = append(done, fmt.Sprintf("renamed to %q", found.config.Name))
	}
	if found.repool {
		err := p.Client.Put(ctx, "/pools", map[string]any{"poolid": n.Pool, vmsParam: strconv.Itoa(vmid), "allow-move": 1}, nil)
		if err != nil {
			return fmt.Errorf("moving volume owner VM %d back into pool %s: %w. Move it by hand", vmid, n.Pool, err)
		}
		done = append(done, "moved out of its pool")
	}
	if what, ok := ctx.Value(ownerRestoredKey{}).(*string); ok {
		*what = strings.Join(done, " and ")
	}
	return nil
}

// vmsParam is Proxmox VE's parameter naming the VMs a pool takes.
const vmsParam = "vms"

// ownerFound is what isVolumeOwner found of a VMID: the node the VM is on, its configuration, and
// whether it is the cluster's volume owner.
type ownerFound struct {
	node   string
	config ownerConfig
	ours   bool
	// misplaced is a VM that is the owner, renamed or taken out of its pool by hand. repool is the
	// latter.
	misplaced, repool bool
}

// describeVolumeOwner sets the owner VM's tags and description where they differ from current.
// Every reconcile comes through here, and each write rewrites the VM's configuration file and
// lands in Proxmox VE's task log.
func (p *Proxmox) describeVolumeOwner(ctx context.Context, node string, vmid int, n Names, current ownerConfig) error {
	config := map[string]any{}
	if tags := volumeOwnerTags; current.Tags != tags {
		config["tags"] = tags
	}
	if description := "Holds the persistent volumes of Kubernetes cluster " + n.Pool + ". Do not delete this VM: deleting it loses every volume of the cluster. It is never started."; current.Description != description {
		config["description"] = description
	}
	if !current.Protection {
		config["protection"] = 1
	}
	if len(config) == 0 {
		return nil
	}
	if err := p.Client.Put(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", node, vmid), config, nil); err != nil {
		return fmt.Errorf("describing volume owner VM %d: %w", vmid, err)
	}
	return nil
}

func (p *Proxmox) ownerNode(ctx context.Context) (string, error) {
	if p.Settings.Node != "" {
		return p.Settings.Node, nil
	}
	var nodes []pveNode
	if err := p.Client.Get(ctx, "/nodes", &nodes); err != nil {
		return "", fmt.Errorf("listing nodes: %w", err)
	}
	slices.SortFunc(nodes, func(a, b pveNode) int { return strings.Compare(a.Node, b.Node) })
	var refused []NodeFault
	for _, node := range nodes {
		if node.Status != nodeOnline {
			continue
		}
		if _, fault := p.probe(ctx, node.Node); fault != "" {
			refused = append(refused, NodeFault{Node: node.Node, Reason: fault})
			continue
		}
		return node.Node, nil
	}
	if len(refused) > 0 {
		return "", fmt.Errorf("no Proxmox VE node that is online answers: %s", faultList(refused))
	}
	return "", errors.New("no Proxmox VE node is online")
}

func (p *Proxmox) clusterRegion(ctx context.Context) (string, error) {
	if p.Settings.Region != "" {
		return p.Settings.Region, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.region != "" {
		return p.region, nil
	}
	region, err := p.readRegion(ctx)
	p.region = region
	return region, err
}

func (p *Proxmox) readRegion(ctx context.Context) (string, error) {
	var status []struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		Local int    `json:"local"`
	}
	if err := p.Client.Get(ctx, "/cluster/status", &status); err != nil {
		return "", fmt.Errorf("reading the cluster status: %w", err)
	}
	for _, s := range status {
		if s.Type == "cluster" {
			return s.Name, nil
		}
	}
	for _, s := range status {
		if s.Type == "node" && s.Local == 1 {
			return s.Name, nil
		}
	}
	return "", errors.New("the Proxmox VE cluster status names neither a cluster nor a node")
}

// waitTask waits for a task to end. A task can hang, as one stuck on storage that stopped
// answering does, and the wait holds one of the controller's four reconcile workers, so it gives
// up after timeout. The next reconcile finds whatever the task did by then. Most tasks end within
// a fraction of a second, so it asks again soon at first and less often the longer one runs.
func (p *Proxmox) waitTask(ctx context.Context, node, upid string, timeout time.Duration) error {
	path := fmt.Sprintf("/nodes/%s/tasks/%s/status", node, url.PathEscape(upid))
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for interval := taskPollFirst; ; interval = min(taskPollGrowth*interval, taskPollMax) {
		var status struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := p.Client.Get(ctx, path, &status); err != nil {
			return fmt.Errorf("reading task %s: %w", upid, err)
		}
		if status.Status == guestStopped {
			if status.ExitStatus != "OK" {
				return fmt.Errorf("on node %s: %w", node, pve.TaskFailed(ctx, p.Client.Get, node, upid, status.ExitStatus))
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for task %s: %w", upid, ctx.Err())
		case <-deadline.C:
			return fmt.Errorf("task %s still running after %s", upid, timeout)
		case <-time.After(interval):
		}
	}
}

const (
	taskPollFirst = 100 * time.Millisecond
	// taskPollGrowth multiplies the wait between looks at a task, up to taskPollMax.
	taskPollGrowth = 2
	taskPollMax    = 2 * time.Second
)

// How long the tasks on a volume owner VM may take. It has no disks of its own, so creating and
// moving it are quick. Deleting it deletes every volume it owns.
const (
	createTaskTimeout = 2 * time.Minute
	moveTaskTimeout   = 5 * time.Minute
	deleteTaskTimeout = 15 * time.Minute
)

// isMissing tells whether Proxmox VE answered that the object does not exist: a 404, or a 500 or
// 400 whose message says so, as go-proxmox reads them. Only an answer counts. A request that got
// none, such as one whose name lookup failed with "no such host", is an error to retry.
func isMissing(err error) bool {
	if proxmox.IsNotFound(err) {
		return true
	}
	// pve.Connect's client turns a 404 into its own APIError before go-proxmox reads it.
	var answered *pve.APIError
	return errors.As(err, &answered) && strings.HasPrefix(answered.Status, "404")
}

// Proxmox VE reports an existing object as a 500 with the reason in the status line, which
// go-proxmox returns as the error text.

func isExisting(err error) bool {
	return err != nil && strings.Contains(err.Error(), "already exists")
}
