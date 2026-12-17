package provisioner

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	holderFull   = maxUnused / 2
	holderListed = 2 * time.Minute
	holderTags   = "kubehenge;volume-copies"
)

type holderVM struct {
	vmid    int
	node    string
	name    string
	created time.Time
}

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
		room, err := p.holderRoomOn(ctx, holders, node)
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

func (p *Proxmox) holderRoomOn(ctx context.Context, holders []holderVM, node string) (bool, error) {
	for _, h := range holders {
		if h.node != node {
			continue
		}
		if !h.created.IsZero() {
			return true, nil
		}
		var config map[string]any
		if err := p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), h.vmid), &config); err != nil {
			return false, fmt.Errorf("reading holder VM %d: %w", h.vmid, err)
		}
		if unusedDisks(config) < holderFull {
			return true, nil
		}
	}
	return false, nil
}

func unusedDisks(config map[string]any) int {
	count := 0
	for k := range config {
		if rest, ok := strings.CutPrefix(k, "unused"); ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
			count++
		}
	}
	return count
}

func (p *Proxmox) volumeHolders(ctx context.Context, n Names) ([]holderVM, error) {
	members, _, err := p.poolMembers(ctx, n.Pool)
	if err != nil {
		return nil, err
	}
	var holders []holderVM
	for _, m := range members {
		if m.Type == qemuType && (m.Name == n.VolumeHolders() || m.Name != n.VolumeOwner && holderTagged(m.Tags)) {
			holders = append(holders, holderVM{vmid: m.VMID, node: m.Node, name: m.Name})
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	recent := p.newHolders[n.Pool][:0]
	for _, h := range p.newHolders[n.Pool] {
		listed := slices.ContainsFunc(holders, func(l holderVM) bool { return l.vmid == h.vmid })
		if !listed && time.Since(h.created) < holderListed {
			recent = append(recent, h)
			holders = append(holders, h)
		}
	}
	if p.newHolders != nil {
		p.newHolders[n.Pool] = recent
	}
	slices.SortFunc(holders, func(a, b holderVM) int { return a.vmid - b.vmid })
	return holders, nil
}

func holderTagged(tags string) bool {
	return hasTags(tags, holderTags)
}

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
		config := map[string]any{
			"tags": holderTags,
			"description": "Holds copies of the persistent volumes of Kubernetes cluster " + n.Pool +
				", made for its volume snapshots, restores and clones, as unused disks. Never started; deleting it deletes them.",
		}
		if err := p.Client.Put(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid), config, nil); err != nil {
			return fmt.Errorf("describing holder VM %d: %w", vmid, err)
		}
		return nil
	}
}

func (p *Proxmox) RemoveEmptyVolumeHolders(ctx context.Context, n Names) error {
	holders, err := p.volumeHolders(ctx, n)
	if err != nil {
		return err
	}
	empty := holders[:0]
	for _, h := range holders {
		var config map[string]any
		err := p.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(h.node), h.vmid), &config)
		if isMissing(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading holder VM %d: %w", h.vmid, err)
		}
		if !holdsDisks(config) {
			empty = append(empty, h)
		}
	}
	return p.destroyVolumeHolders(ctx, empty)
}

func holdsDisks(config map[string]any) bool {
	for k := range config {
		if isDiskKey(k) {
			return true
		}
	}
	return false
}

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

func (p *Proxmox) removeVolumeHolders(ctx context.Context, n Names) error {
	holders, err := p.volumeHolders(ctx, n)
	if err != nil {
		return err
	}
	return p.destroyVolumeHolders(ctx, holders)
}

func (p *Proxmox) destroyVolumeHolders(ctx context.Context, holders []holderVM) error {
	for _, h := range holders {
		err := p.destroyVM(ctx, h.node, h.vmid)
		if isMissing(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("deleting holder VM %d on node %s: %w", h.vmid, h.node, err)
		}
	}
	return nil
}
