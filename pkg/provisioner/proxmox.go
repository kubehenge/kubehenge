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

const volumeOwnerTags = "kubehenge;volumes"

type Settings struct {
	Group         string
	Role          string
	DatastoreRole string
	// Only Permissions.Modify on / may grant anything on /, so a cluster gets Sys.Audit through this group.
	SysAuditGroup string
	Node          string
	Region        string
}

type Credentials struct {
	TokenID         string
	TokenSecret     string
	VolumeOwner     int
	VolumeOwnerNode string
	Region          string
}

type Proxmox struct {
	Client       *proxmox.Client
	Accounts     *pve.Accounts
	Settings     Settings
	ProbeTTL     time.Duration
	ProbeTimeout time.Duration
	Now          func() time.Time
	Connect      func(token string) (*proxmox.Client, error)

	mu         sync.Mutex
	region     string
	probes     map[string]nodeProbe
	siteCache  templates.SiteCache
	versions   versionCache
	faults     []NodeFault
	newHolders map[string][]holderVM
}

type Access struct {
	DatastoreAllocate []string
	SysAudit          bool
}

func (p *Proxmox) Ensure(ctx context.Context, n Names, access Access, held Credentials, record func(Credentials) error) (Credentials, error) {
	if held.VolumeOwner == 0 {
		if err := templates.CheckTags(ctx, p.Client, strings.Split(volumeOwnerTags, ";")); err != nil {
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
	if c.Region == "" || p.Settings.Region != "" {
		if c.Region, err = p.clusterRegion(ctx); err != nil {
			return c, err
		}
	}
	return c, nil
}

func (p *Proxmox) Remove(ctx context.Context, n Names, held Credentials, storages []string, force bool) ([]string, error) {
	members, found, err := p.poolMembers(ctx, n.Pool)
	if err != nil {
		return nil, err
	}
	owners, err := p.volumeOwners(ctx, n, held, members)
	if err != nil {
		return nil, err
	}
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
	if err := p.Client.Delete(ctx, "/access/users/"+url.PathEscape(n.User), nil); err != nil && !isMissing(err) {
		return nil, fmt.Errorf("deleting user %s: %w", n.User, err)
	}
	if !found || kept {
		return left, nil
	}
	if err := p.Client.Delete(ctx, "/pools?"+url.Values{"poolid": {n.Pool}}.Encode(), nil); err != nil && !isMissing(err) {
		return nil, fmt.Errorf("deleting pool %s: %w", n.Pool, err)
	}
	return left, nil
}

type StorageInactiveError struct{ Storage string }

func (e *StorageInactiveError) Error() string {
	return fmt.Sprintf("storage %s is not active on any node, the delete waits for it", e.Storage)
}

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

func (p *Proxmox) Protect(ctx context.Context, node string, vmid int) error {
	// Setting and clearing the flag need VM.Config.Options on the VM.
	return p.setProtection(ctx, node, vmid, 1)
}

func (p *Proxmox) Unprotect(ctx context.Context, node string, vmid int) error {
	return p.setProtection(ctx, node, vmid, 0)
}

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

func (p *Proxmox) goneOwnerNode(ctx context.Context, node string, vmid int, cause error) error {
	removed, err := removedNodes(ctx, p.Client, map[int64]pveGuest{int64(vmid): {Node: node}})
	if err != nil || !removed[node] {
		return cause
	}
	return fmt.Errorf("volume owner VM %d is on node %s, which was removed from the Proxmox VE cluster. Move its configuration to a live node: mv /etc/pve/nodes/%s/qemu-server/%d.conf /etc/pve/nodes/<node>/qemu-server/: %w", vmid, node, node, vmid, cause)
}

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

func (p *Proxmox) destroyVM(ctx context.Context, node string, vmid int) error {
	// The search for disks fails on one broken storage, so a failed destroy is retried once without it.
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

const nodeOnline = "online"

const (
	qemuType  = "qemu"
	vmidParam = "vmid"
)

type pveNode struct {
	Node   string `json:"node"`
	Status string `json:"status"`
	Mem    int64  `json:"mem"`
	MaxMem int64  `json:"maxmem"`
}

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

type volumesHeldError struct {
	vmid int
	node string
	msg  string
}

func (e *volumesHeldError) Error() string { return e.msg }

type volumeSweep struct {
	p         *Proxmox
	owner     *ownerVM
	nodes     []pveNode
	states    map[string]map[string]nodeStorage
	ownerNode string
	force     bool
	skipped   []string
}

func (v *volumeSweep) skip(s storageConfig, node string) {
	v.skipped = append(v.skipped, fmt.Sprintf("the volumes of volume owner VM %d on storage %s of node %s", v.owner.vmid, s.Storage, node))
}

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

func (v *volumeSweep) onNode(ctx context.Context, s storageConfig, node pveNode) (bool, error) {
	if node.Status != nodeOnline {
		return false, v.offline(s, node)
	}
	st, listed, err := v.state(ctx, node.Node, s.Storage)
	if err != nil {
		return false, err
	}
	if listed && bool(st.Enabled) && !bool(st.Active) && s.Shared == 0 && node.Node != v.ownerNode {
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

func (v *volumeSweep) skipOwnerNode(s storageConfig, node string) {
	if s.Shared == 0 && node == v.ownerNode {
		v.skip(s, node)
	}
}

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

func (v *volumeSweep) inactive(s storageConfig, node string) error {
	if !v.force {
		return fmt.Errorf("storage %s of this cluster is not active on node %s: the volumes of owner VM %d on it are deleted once it is active", s.Storage, node, v.owner.vmid)
	}
	v.skip(s, node)
	return nil
}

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

type nodeStorage struct {
	Storage string  `json:"storage"`
	Active  pveFlag `json:"active"`
	Enabled pveFlag `json:"enabled"`
}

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

func (p *Proxmox) poolMembers(ctx context.Context, pool string) ([]poolMember, bool, error) {
	info, err := p.poolDetails(ctx, pool)
	return info.Members, info.Found, err
}

type poolInfo struct {
	Comment string       `json:"comment"`
	Members []poolMember `json:"members"`
	Found   bool         `json:"-"`
}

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

const poolComment = "Kubernetes cluster created by Kubehenge"

func (p *Proxmox) ensurePool(ctx context.Context, pool string) ([]poolMember, error) {
	info, err := p.poolDetails(ctx, pool)
	if err != nil {
		return nil, err
	}
	if info.Found {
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

func withTokenRemakeRefused(ctx context.Context) (context.Context, *string) {
	text := new(string)
	return context.WithValue(ctx, tokenRemakeRefusedKey{}, text), text
}

func withTokenReplaced(ctx context.Context) (context.Context, *bool) {
	flag := new(bool)
	return context.WithValue(ctx, tokenReplacedKey{}, flag), flag
}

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

type pveUser struct {
	Groups  []string    `json:"groups"`
	Enable  *pveFlag    `json:"enable"`
	Expire  json.Number `json:"expire"`
	Comment string      `json:"comment"`
	Email   string      `json:"email"`
	First   string      `json:"firstname"`
}

func userUsable(user *pveUser, now time.Time) bool {
	if user.Enable != nil && !*user.Enable {
		return false
	}
	expire, err := user.Expire.Int64()
	return err != nil || expire <= 0 || expire > now.Unix()
}

const tokenRepairInterval = time.Hour

const stampMarker = "; token made "

func tokenMadeAt(comment string) (time.Time, bool) {
	_, stamp, found := strings.Cut(comment, stampMarker)
	if !found {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, stamp)
	return at, err == nil
}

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

const groupsParam = "groups"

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

const storageACLPath = "/storage/"

type grant struct {
	role      string
	propagate int
}

func (p *Proxmox) wantedGrants(n Names, access Access) (map[string]grant, error) {
	wanted := map[string]grant{"/pool/" + n.Pool: {p.Settings.Role, 1}}
	for _, s := range access.DatastoreAllocate {
		if p.Settings.DatastoreRole == "" {
			return nil, fmt.Errorf("granting %s Datastore.Allocate on storage %s: the controller has no role for it", n.User, s)
		}
		// Proxmox VE lets a token without Permissions.Modify grant propagated privileges only where it holds them propagated.
		wanted[storageACLPath+s] = grant{p.Settings.DatastoreRole, 0}
	}
	return wanted, nil
}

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
		adopted, err := p.adoptVolumeOwner(ctx, n, c, members, record)
		if err != nil || adopted.VolumeOwner != 0 {
			return adopted, err
		}
	}
	node, err := p.ownerNode(ctx)
	if err != nil {
		return c, err
	}
	// A VMID Proxmox VE offers is not reserved: another create can take it first and this one is then refused.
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
	// Proxmox VE checks every other setting against the VM's own path while creating it, before its pool's rights reach it.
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

type pveFlag bool

func (f *pveFlag) UnmarshalJSON(data []byte) error {
	switch strings.Trim(string(data), `"`) {
	case "1", "true":
		*f = true
	default:
		*f = false
	}
	return nil
}

func (p *Proxmox) setProtection(ctx context.Context, node string, vmid, value int) error {
	err := p.Client.Put(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid), map[string]any{"protection": value}, nil)
	if err != nil && !isMissing(err) {
		return fmt.Errorf("setting protection=%d on VM %d: %w", value, vmid, err)
	}
	return nil
}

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

func ownerTagged(tags string) bool {
	return hasTags(tags, volumeOwnerTags)
}

func hasTags(tags, want string) bool {
	have := strings.FieldsFunc(tags, func(r rune) bool { return r == ';' || r == ',' })
	return !slices.ContainsFunc(strings.Split(want, ";"), func(t string) bool { return !slices.Contains(have, t) })
}

type ownerRestoredKey struct{}

func withOwnerRestored(ctx context.Context) (context.Context, *string) {
	what := new(string)
	return context.WithValue(ctx, ownerRestoredKey{}, what), what
}

func (p *Proxmox) keepVolumeOwner(ctx context.Context, n Names, vmid int, found *ownerFound) error {
	if found.misplaced {
		if err := p.restoreVolumeOwner(ctx, n, vmid, found); err != nil {
			return err
		}
	}
	return p.describeVolumeOwner(ctx, found.node, vmid, n, found.config)
}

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

const vmsParam = "vms"

type ownerFound struct {
	node              string
	config            ownerConfig
	ours              bool
	misplaced, repool bool
}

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
	taskPollFirst  = 100 * time.Millisecond
	taskPollGrowth = 2
	taskPollMax    = 2 * time.Second
)

const (
	createTaskTimeout = 2 * time.Minute
	moveTaskTimeout   = 5 * time.Minute
	deleteTaskTimeout = 15 * time.Minute
)

func isMissing(err error) bool {
	if proxmox.IsNotFound(err) {
		return true
	}
	// pve.Connect's client turns a 404 into its own APIError before go-proxmox reads it.
	var answered *pve.APIError
	return errors.As(err, &answered) && strings.HasPrefix(answered.Status, "404")
}

// Proxmox VE reports an existing object as a 500 with the reason in the status line.

func isExisting(err error) bool {
	return err != nil && strings.Contains(err.Error(), "already exists")
}
