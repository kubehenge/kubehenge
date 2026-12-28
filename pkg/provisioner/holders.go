package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
)

const (
	// holderFull is how many copies a holder VM holds before the controller adds another on its
	// node. The proxy fills a holder up to Proxmox VE's 256 unused disks, so the rest is the room the
	// cluster's copies have until the controller next looks.
	holderFull = maxUnused / 2
	// holderListed is how long Proxmox VE may take to list a new VM in its pool, during which the
	// controller counts a holder it created without seeing it.
	holderListed = 2 * time.Minute
	// holderTags mark a holder VM in Proxmox VE's interface.
	holderTags = "kubehenge;" + volumeCopiesTag
	// volumeCopiesTag is the tag that sets a holder VM apart from the volume owner.
	volumeCopiesTag = "volume-copies"
)

// holderVM is a cluster's holder VM.
type holderVM struct {
	vmid    int
	node    string
	name    string
	created time.Time
	// unread is why the configuration of a tagged VM without a name could not be read. Such a VM
	// may be a person's own, so it is never changed or destroyed.
	unread error
}

// EnsureVolumeHolders gives the cluster a holder VM with room for copies on each of nodes: a VM in
// its pool, never started and without disks of its own, whose unused disks the CSI plugin's proxy
// makes the copies of the cluster's volumes. Proxmox VE names a copy after the VM it is a disk of,
// so the cluster's token reaches it, and Proxmox VE lets a VM have 256 unused disks. Holders are
// never moved, as moving a VM copies its unused disks along, and never removed before the cluster.
func (p *Proxmox) EnsureVolumeHolders(ctx context.Context, n Names, nodes []string) error {
	holders, err := p.volumeHolders(ctx, n)
	if err != nil {
		return err
	}
	for _, h := range holders {
		if h.name == "" || h.name == n.VolumeHolders() {
			continue
		}
		path := fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(h.node), h.vmid)
		if err := p.Client.Put(ctx, path, map[string]any{"name": n.VolumeHolders()}, nil); err != nil {
			return fmt.Errorf("renaming holder VM %d back to %s: %w", h.vmid, n.VolumeHolders(), err)
		}
	}
	for _, node := range nodes {
		room, err := p.holderRoomOn(ctx, n, holders, node)
		if err != nil {
			return err
		}
		if !room {
			if err = p.createVolumeHolder(ctx, n, node); err != nil {
				return err
			}
		}
	}
	return nil
}

// holderRoomOn reports whether a holder on node has room for more copies: one it created lately
// has. A holder read here that lacks its tags or description gets them: a failure is logged and
// tried again with the next read, as the holder works without them.
func (p *Proxmox) holderRoomOn(ctx context.Context, n Names, holders []holderVM, node string) (bool, error) {
	for _, h := range holders {
		if h.node != node {
			continue
		}
		if !h.created.IsZero() {
			return true, nil
		}
		if h.unread != nil {
			return false, fmt.Errorf("reading holder VM %d: %w", h.vmid, h.unread)
		}
		var config map[string]any
		if err := p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), h.vmid), &config); err != nil {
			if p.vmGone(ctx, h.vmid, err) {
				continue
			}
			return false, fmt.Errorf("reading holder VM %d: %w", h.vmid, err)
		}
		if err := p.describeHolder(ctx, node, h.vmid, n, config); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "describing a holder VM")
		}
		if unusedDisks(config) < holderFull {
			return true, nil
		}
	}
	return false, nil
}

// unusedDisks counts a VM configuration's unused disks.
func unusedDisks(config map[string]any) int {
	count := 0
	for k := range config {
		if rest, ok := strings.CutPrefix(k, "unused"); ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
			count++
		}
	}
	return count
}

// volumeHolders are the cluster's holder VMs: those of its pool by the holders' name or tag, so a
// holder renamed by hand is still found, with those created too lately to be listed yet.
// Proxmox VE gives no tags in a pool's members, and no name while the VM's node does not report.
func (p *Proxmox) volumeHolders(ctx context.Context, n Names) ([]holderVM, error) {
	members, _, err := p.poolMembers(ctx, n.Pool)
	if err != nil {
		return nil, err
	}
	var guests []pveResource
	if err := p.Client.Get(ctx, "/cluster/resources?type=vm", &guests); err != nil {
		return nil, fmt.Errorf("listing the VMs: %w", err)
	}
	tags := map[int]string{}
	for i := range guests {
		tags[int(guests[i].VMID)] = guests[i].Tags
	}
	var holders []holderVM
	for _, m := range members {
		if m.Type != qemuType {
			continue
		}
		h := holderVM{vmid: m.VMID, node: m.Node, name: m.Name}
		if m.Name != n.VolumeHolders() {
			if m.Name == n.VolumeOwner || !holderTagged(tags[m.VMID]) {
				continue
			}
			described, err := p.describedAsHolder(ctx, n, m)
			switch {
			case err == nil && described:
			case err != nil && !isMissing(err) && m.Name == "":
				h.unread = err
			default:
				continue
			}
		}
		holders = append(holders, h)
	}
	holders = p.withNewHolders(n.Pool, holders)
	slices.SortFunc(holders, func(a, b holderVM) int { return a.vmid - b.vmid })
	return holders, nil
}

// withNewHolders adds the pool's holders created too lately to be listed.
func (p *Proxmox) withNewHolders(pool string, holders []holderVM) []holderVM {
	p.mu.Lock()
	defer p.mu.Unlock()
	recent := p.newHolders[pool][:0]
	for _, h := range p.newHolders[pool] {
		listed := slices.ContainsFunc(holders, func(l holderVM) bool { return l.vmid == h.vmid })
		if !listed && time.Since(h.created) < holderListed {
			recent = append(recent, h)
			holders = append(holders, h)
		}
	}
	if p.newHolders != nil {
		p.newHolders[pool] = recent
	}
	return holders
}

// describedAsHolder reports whether a tagged VM's description, which the holder got with its tags,
// names this cluster.
func (p *Proxmox) describedAsHolder(ctx context.Context, n Names, m poolMember) (bool, error) {
	var config map[string]any
	if err := p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(m.Node), m.VMID), &config); err != nil {
		return false, err //nolint:wrapcheck // the callers name the VM
	}
	description, ok := config["description"].(string)
	return ok && strings.Contains(description, holderDescription(n)), nil
}

// holderDescription is how a holder VM's description starts.
func holderDescription(n Names) string {
	return "Holds copies of the persistent volumes of Kubernetes cluster " + n.Pool + ","
}

// holderTagged reports whether tags hold every tag of a holder VM.
func holderTagged(tags string) bool {
	return hasTags(tags, holderTags)
}

// createVolumeHolder creates a holder VM on node.
func (p *Proxmox) createVolumeHolder(ctx context.Context, n Names, node string) error {
	for attempt := 1; ; attempt++ {
		var next string
		if err := p.Client.Get(ctx, "/cluster/nextid", &next); err != nil {
			return fmt.Errorf("choosing a VMID: %w", err)
		}
		var vmid int
		if _, err := fmt.Sscan(next, &vmid); err != nil {
			return fmt.Errorf("choosing a VMID: %q: %w", next, err)
		}
		// As the owner: Proxmox VE checks every other setting against the VM's own path while
		// creating it, before its pool's rights reach it, so the rest comes after.
		var upid string
		err := p.Client.Post(ctx, fmt.Sprintf("/nodes/%s/qemu", url.PathEscape(node)), map[string]any{vmidParam: vmid, "name": n.VolumeHolders(), "pool": n.Pool}, &upid)
		switch {
		case isExisting(err) && attempt < volumeOwnerAttempts:
			continue
		case err != nil:
			return fmt.Errorf("creating a holder VM on node %s: %w", node, err)
		}
		p.mu.Lock()
		if p.newHolders == nil {
			p.newHolders = map[string][]holderVM{}
		}
		p.newHolders[n.Pool] = append(p.newHolders[n.Pool], holderVM{vmid: vmid, node: node, created: time.Now()})
		p.mu.Unlock()
		if err := p.waitTask(ctx, node, upid, createTaskTimeout); err != nil {
			return fmt.Errorf("creating holder VM %d: %w", vmid, err)
		}
		return p.describeHolder(ctx, node, vmid, n, nil)
	}
}

// withHolderTags adds the holder tags to the tags a VM has, keeping every other tag.
func withHolderTags(current any) (string, bool) {
	have, ok := current.(string)
	if !ok {
		have = ""
	}
	tags := strings.FieldsFunc(have, func(r rune) bool { return r == ';' || r == ',' || r == ' ' })
	changed := false
	for t := range strings.SplitSeq(holderTags, ";") {
		if !slices.Contains(tags, t) {
			tags = append(tags, t)
			changed = true
		}
	}
	return strings.Join(tags, ";"), changed
}

// describeHolder sets the holder VM's tags and description where they differ from current.
func (p *Proxmox) describeHolder(ctx context.Context, node string, vmid int, n Names, current map[string]any) error {
	config := map[string]any{}
	if tags, changed := withHolderTags(current["tags"]); changed {
		config["tags"] = tags
	}
	description := holderDescription(n) +
		" made for its volume snapshots, restores and clones, as unused disks. It is never started. Deleting it deletes them."
	if current["description"] != description {
		config["description"] = description
	}
	if len(config) == 0 {
		return nil
	}
	if err := p.Client.Put(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid), config, nil); err != nil {
		return fmt.Errorf("describing holder VM %d: %w", vmid, err)
	}
	return nil
}

// RemoveEmptyVolumeHolders destroys the cluster's holder VMs that hold no disk, once the cluster no
// longer takes volume snapshots and no copy is left. A holder that still has a disk stays until the
// cluster goes: no record says whose it is, and a persistent volume may still use it. A holder that
// cannot be read is skipped, and false says to look again later.
func (p *Proxmox) RemoveEmptyVolumeHolders(ctx context.Context, n Names) (bool, error) {
	holders, err := p.volumeHolders(ctx, n)
	if err != nil {
		return false, err
	}
	all := true
	empty := holders[:0]
	for _, h := range holders {
		var config map[string]any
		err := h.unread
		if err == nil {
			err = p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(h.node), h.vmid), &config)
		}
		switch {
		case p.vmGone(ctx, h.vmid, err):
		case err != nil:
			ctrl.LoggerFrom(ctx).Info("cannot read a holder VM", "vmid", h.vmid, "node", h.node, "error", err.Error())
			all = false
		case !holdsDisks(config):
			empty = append(empty, h)
		}
	}
	return all, p.destroyVolumeHolders(ctx, empty)
}

// holdsDisks reports whether a VM configuration names any disk, attached or unused.
func holdsDisks(config map[string]any) bool {
	for k := range config {
		if isDiskKey(k) {
			return true
		}
	}
	return false
}

// isDiskKey reports whether a VM configuration key holds a disk, such as scsi0 or unused12.
func isDiskKey(k string) bool {
	rest := strings.TrimLeft(k, "abcdefghijklmnopqrstuvwxyz")
	if rest == "" || strings.Trim(rest, "0123456789") != "" {
		return false
	}
	switch k[:len(k)-len(rest)] {
	case "scsi", "virtio", "sata", "ide", "unused", "efidisk", "tpmstate":
		return true
	}
	return false
}

// removeVolumeHolders destroys the cluster's holder VMs with the copies they hold, as the cluster
// goes. unread are those whose configuration could not be read, which stay for now.
func (p *Proxmox) removeVolumeHolders(ctx context.Context, n Names, unread map[int]error) error {
	holders, err := p.volumeHolders(ctx, n)
	if err != nil {
		return err
	}
	for i := range holders {
		if err := unread[holders[i].vmid]; err != nil {
			holders[i].unread = err
		}
	}
	return p.destroyVolumeHolders(ctx, holders)
}

// destroyVolumeHolders destroys holder VMs with their disks, each on its own node, where its disks
// are. One that fails does not keep the others.
func (p *Proxmox) destroyVolumeHolders(ctx context.Context, holders []holderVM) error {
	var errs []error
	for _, h := range holders {
		err := h.unread
		if err == nil {
			err = p.destroyVM(ctx, h.node, h.vmid)
		}
		if err == nil || isMissing(err) {
			continue
		}
		cause := fmt.Errorf("deleting holder VM %d on node %s: %w", h.vmid, h.node, err)
		if h.unread != nil {
			cause = fmt.Errorf("reading holder VM %d on node %s, start the node or abandon the deletion: %w", h.vmid, h.node, err)
		}
		if fix := p.removedNodeFix(ctx, "holder VM", h.node, h.vmid, cause); fix != nil {
			cause = fix
		}
		errs = append(errs, cause)
	}
	return errors.Join(errs...)
}
