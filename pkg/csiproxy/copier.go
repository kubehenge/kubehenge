package csiproxy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Proxmox VE lets a VM have unused0 to unused255 and scsi0 to scsi30.
	maxUnused   = 256
	maxSCSI     = 31
	copyTimeout = 24 * time.Hour
)

var errRefused = errors.New("refused")

type copyAsk struct {
	Storage    string
	Source     string
	Target     string
	Node       string
	TargetNode string
}

type job struct {
	done chan struct{}
	err  error
}

func (p *Proxy) startCopy(ctx context.Context, c *pve, ask *copyAsk) *job {
	p.jobsMu.Lock()
	defer p.jobsMu.Unlock()
	key := ask.Storage + ":" + ask.Target
	if j, ok := p.jobs[key]; ok {
		return j
	}
	if p.jobs == nil {
		p.jobs = map[string]*job{}
	}
	j := &job{done: make(chan struct{})}
	p.jobs[key] = j
	go func() {
		copyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyTimeout)
		defer cancel()
		j.err = p.makeCopy(copyCtx, c, ask)
		p.jobsMu.Lock()
		delete(p.jobs, key)
		p.jobsMu.Unlock()
		close(j.done)
	}()
	return j
}

func (p *Proxy) makeCopy(ctx context.Context, c *pve, ask *copyAsk) error {
	p.copying.Lock()
	defer p.copying.Unlock()
	rec, found, err := p.record(ctx, ask.Storage, ask.Target)
	if err != nil {
		return err
	}
	if found && rec.State == stateDone {
		return nil
	}
	if !found {
		if rec, err = p.plan(ctx, c, ask); errors.Is(err, errRefused) {
			p.refused(ctx, ask, err)
			return err
		}
	}
	if err != nil {
		p.failed(ctx, ask, err)
		return err
	}
	if err := p.copyInto(ctx, c, &rec); err != nil {
		p.failed(ctx, ask, err)
		return err
	}
	p.Log.Info("copied a volume", "volume", rec.PluginID(), "source", rec.Source, "copy", rec.Real,
		"holder", rec.Holder, "node", rec.Node)
	return nil
}

func (p *Proxy) plan(ctx context.Context, c *pve, ask *copyAsk) (Copy, error) {
	holders, err := p.holders(ctx, c)
	if err != nil {
		return Copy{}, err
	}
	if err = p.check(ask, holders); err != nil {
		return Copy{}, err
	}
	exists, err := volumeExists(ctx, c, ask.Node, ask.Storage, ask.Storage+":"+ask.Target)
	if err != nil {
		return Copy{}, err
	}
	if exists {
		return Copy{}, fmt.Errorf("%w: %s:%s is there already", errRefused, ask.Storage, ask.Target)
	}
	h, cfg, err := holderWithRoom(ctx, c, holders, ask.Node)
	if err != nil {
		return Copy{}, err
	}
	slot := ""
	for i := range maxSCSI {
		if _, used := cfg["scsi"+strconv.Itoa(i)]; !used {
			slot = "scsi" + strconv.Itoa(i)
			break
		}
	}
	if slot == "" {
		return Copy{}, fmt.Errorf("holder VM %d has no free SCSI disk", h.VMID)
	}
	rec := Copy{
		Name: recordName(ask.Storage, ask.Target), Storage: ask.Storage, Volume: ask.Target, Source: ask.Source,
		Node: h.Node, Holder: h.VMID, Slot: slot, State: stateCopying,
		Before: slices.Sorted(maps.Values(cfg.volumes())),
	}
	if err = p.Client.Create(ctx, rec.configMap()); err != nil {
		return Copy{}, fmt.Errorf("recording the copy: %w", err)
	}
	p.Log.Info("copying a volume", "volume", rec.PluginID(), "source", rec.Source, "holder", rec.Holder, "node", rec.Node)
	return rec, nil
}

func (p *Proxy) check(ask *copyAsk, holders []vm) error {
	storage, name, ok := splitVolID(ask.Source)
	switch {
	case !p.Copies:
		return fmt.Errorf("%w: volume copies are switched off for this cluster", errRefused)
	case !ok || storage != ask.Storage:
		return fmt.Errorf("%w: volume %s is not on storage %s", errRefused, ask.Source, ask.Storage)
	case ask.Node == "" || strings.ContainsAny(ask.Node, "/:"):
		return fmt.Errorf("%w: %q is not a node's name", errRefused, ask.Node)
	case ask.TargetNode != "" && ask.TargetNode != ask.Node:
		return fmt.Errorf("%w: a copy stays on its source's node %s, and cannot land on node %s", errRefused, ask.Node, ask.TargetNode)
	}
	owners := []int{p.Owner}
	for _, h := range holders {
		owners = append(owners, h.VMID)
	}
	if id := volumeVMID(name); id == 0 || !slices.Contains(owners, id) {
		return fmt.Errorf("%w: volume %s is not one of the cluster's own, named after its volume owner VM %d or one of its holder VMs", errRefused, ask.Source, p.Owner)
	}
	if volumeVMID(ask.Target) != p.Owner {
		return fmt.Errorf("%w: %s is not named after the cluster's volume owner VM %d", errRefused, ask.Target, p.Owner)
	}
	return nil
}

func (p *Proxy) copyInto(ctx context.Context, c *pve, rec *Copy) error {
	cfg, err := c.config(ctx, rec.Node, rec.Holder)
	if err != nil {
		return err
	}
	if len(newVolumes(cfg, rec)) == 0 {
		if err = p.importCopy(ctx, c, rec); err != nil {
			return err
		}
		if cfg, err = c.config(ctx, rec.Node, rec.Holder); err != nil {
			return err
		}
	}
	return p.keep(ctx, c, rec, cfg)
}

func (p *Proxy) importCopy(ctx context.Context, c *pve, rec *Copy) error {
	if rec.Task == "" {
		// While an earlier try's import task holds the holder's configuration, Proxmox VE refuses a new one.
		params := url.Values{rec.Slot: {rec.Storage + ":0,import-from=" + rec.Source + ",format=raw"}}
		if err := c.call(ctx, http.MethodPost, vmPath(rec.Node, rec.Holder)+"/config", params, &rec.Task); err != nil {
			return p.forget(ctx, rec, fmt.Errorf("starting the copy: %w", err))
		}
		if err := p.Client.Update(ctx, rec.configMap()); err != nil {
			return fmt.Errorf("recording the copy's task: %w", err)
		}
	}
	if rec.Task == "" {
		return nil
	}
	status, err := c.taskStatus(ctx, rec.Node, rec.Task, p.Poll)
	if err != nil {
		return err
	}
	if status != "OK" {
		return p.forget(ctx, rec, fmt.Errorf("the copy's task %s ended: %s", rec.Task, status))
	}
	return nil
}

func (p *Proxy) keep(ctx context.Context, c *pve, rec *Copy, cfg vmConfig) error {
	found := newVolumes(cfg, rec)
	if len(found) == 0 {
		return p.forget(ctx, rec, errors.New("the copy's task ended without a new volume"))
	}
	kept := found[0]
	if v, ok := cfg.volumes()[rec.Slot]; ok && slices.Contains(found, v) {
		kept = v
	}
	for _, v := range found {
		if key := cfg.keyOf(v); !strings.HasPrefix(key, "unused") {
			if err := c.call(ctx, http.MethodPut, vmPath(rec.Node, rec.Holder)+"/config", url.Values{"delete": {key}}, nil); err != nil {
				return fmt.Errorf("detaching %s from holder VM %d: %w", v, rec.Holder, err)
			}
		}
	}
	cfg, err := c.config(ctx, rec.Node, rec.Holder)
	if err != nil {
		return err
	}
	for _, v := range newVolumes(cfg, rec) {
		if v == kept {
			continue
		}
		if err := deleteUnused(ctx, c, rec.Node, rec.Holder, cfg, v); err != nil {
			return err
		}
		p.Log.Warn("deleted a volume an earlier try at the copy left", "volume", rec.PluginID(), "left", v, "holder", rec.Holder)
	}
	if key := cfg.keyOf(kept); !strings.HasPrefix(key, "unused") {
		return fmt.Errorf("the copy %s is no unused disk of holder VM %d", kept, rec.Holder)
	}
	rec.Real, rec.State = kept, stateDone
	if err := p.Client.Update(ctx, rec.configMap()); err != nil {
		return fmt.Errorf("recording the copy: %w", err)
	}
	return nil
}

func newVolumes(cfg vmConfig, rec *Copy) []string {
	var found []string
	for _, v := range cfg.volumes() {
		if !slices.Contains(rec.Before, v) && !slices.Contains(found, v) {
			found = append(found, v)
		}
	}
	slices.Sort(found)
	return found
}

func (p *Proxy) forget(ctx context.Context, rec *Copy, why error) error {
	if err := p.dropRecord(ctx, rec); err != nil {
		return errors.Join(why, fmt.Errorf("deleting the copy's record: %w", err))
	}
	return why
}

func (p *Proxy) dropRecord(ctx context.Context, rec *Copy) error {
	cm := &corev1.ConfigMap{}
	if err := p.Client.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: rec.Name}, cm); err != nil {
		return ignoreNotFound(err)
	}
	cm.Finalizers = nil
	if err := ignoreNotFound(p.Client.Update(ctx, cm)); err != nil {
		return err
	}
	return ignoreNotFound(p.Client.Delete(ctx, cm))
}

func ignoreNotFound(err error) error {
	if err = client.IgnoreNotFound(err); err != nil {
		return fmt.Errorf("record %s: %w", Namespace, err)
	}
	return nil
}

func deleteUnused(ctx context.Context, c *pve, node string, vmid int, cfg vmConfig, volid string) error {
	key := cfg.keyOf(volid)
	if key == "" {
		return nil
	}
	if err := c.call(ctx, http.MethodPut, vmPath(node, vmid)+"/config", url.Values{"delete": {key}}, nil); err != nil {
		return fmt.Errorf("deleting %s of holder VM %d: %w", volid, vmid, err)
	}
	if strings.HasPrefix(key, "unused") {
		return nil
	}
	cfg, err := c.config(ctx, node, vmid)
	if err != nil {
		return err
	}
	return deleteUnused(ctx, c, node, vmid, cfg, volid)
}

func (p *Proxy) deleteCopy(ctx context.Context, c *pve, rec *Copy) error {
	p.copying.Lock()
	defer p.copying.Unlock()
	cfg, err := c.config(ctx, rec.Node, rec.Holder)
	if err != nil {
		return err
	}
	if err := deleteUnused(ctx, c, rec.Node, rec.Holder, cfg, rec.Real); err != nil {
		return err
	}
	if err := p.dropRecord(ctx, rec); err != nil {
		return fmt.Errorf("deleting the copy's record: %w", err)
	}
	p.Log.Info("deleted a volume copy", "volume", rec.PluginID(), "copy", rec.Real, "holder", rec.Holder, "node", rec.Node)
	return nil
}

func (p *Proxy) record(ctx context.Context, storage, volume string) (Copy, bool, error) {
	cm := &corev1.ConfigMap{}
	err := p.Client.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: recordName(storage, volume)}, cm)
	if apierrors.IsNotFound(err) {
		return Copy{}, false, nil
	}
	if err != nil {
		return Copy{}, false, fmt.Errorf("reading the copy's record: %w", err)
	}
	rec, err := parseCopy(cm)
	if err != nil {
		return Copy{}, false, err
	}
	if rec.Storage != storage || rec.Volume != volume {
		return Copy{}, false, fmt.Errorf("record %s is of another copy", cm.Name)
	}
	return rec, true, nil
}

func (p *Proxy) holders(ctx context.Context, c *pve) ([]vm, error) {
	all, err := c.vms(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the holder VMs: %w", err)
	}
	var holders []vm
	for _, v := range all {
		if v.Name == p.Holders && (v.Pool == "" || v.Pool == p.Pool) && v.VMID != p.Owner {
			holders = append(holders, v)
		}
	}
	slices.SortFunc(holders, func(a, b vm) int { return a.VMID - b.VMID })
	return holders, nil
}

func holderWithRoom(ctx context.Context, c *pve, holders []vm, node string) (vm, vmConfig, error) {
	for _, h := range holders {
		if h.Node != node {
			continue
		}
		cfg, err := c.config(ctx, h.Node, h.VMID)
		if err != nil {
			return vm{}, nil, err
		}
		if cfg.unused() < maxUnused-1 {
			return h, cfg, nil
		}
	}
	return vm{}, nil, fmt.Errorf("no holder VM on node %s has room for another copy yet; Kubehenge's controller adds one", node)
}

type contentEntry struct {
	VolID string `json:"volid"`
}

func volumeExists(ctx context.Context, c *pve, node, storage, volid string) (bool, error) {
	var content []contentEntry
	path := "/nodes/" + url.PathEscape(node) + "/storage/" + url.PathEscape(storage) + "/content"
	if err := c.call(ctx, http.MethodGet, path, nil, &content); err != nil {
		return false, err
	}
	return slices.Contains(content, contentEntry{VolID: volid}), nil
}

func (p *Proxy) refused(ctx context.Context, ask *copyAsk, err error) {
	p.Log.Warn("refused a volume copy", "volume", ask.Storage+":"+ask.Target, "source", ask.Source, "node", ask.Node, "reason", err.Error())
	p.event(ctx, "VolumeCopyFailed", fmt.Sprintf("Copying %s into %s:%s: %v", ask.Source, ask.Storage, ask.Target, err))
}

func (p *Proxy) failed(ctx context.Context, ask *copyAsk, err error) {
	p.Log.Error("a volume copy failed", "volume", ask.Storage+":"+ask.Target, "source", ask.Source, "node", ask.Node, "error", err.Error())
	p.event(ctx, "VolumeCopyFailed", fmt.Sprintf("Copying %s into %s:%s failed: %v", ask.Source, ask.Storage, ask.Target, err))
}

func (p *Proxy) event(ctx context.Context, reason, message string) {
	if p.Pod.Name == "" {
		return
	}
	now := metav1.Now()
	e := &corev1.Event{
		Namespace: p.Pod.Namespace, GenerateName: p.Pod.Name + ".",
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: p.Pod.Namespace, Name: p.Pod.Name},
		Reason:         reason, Message: message, Type: corev1.EventTypeWarning,
		Source:         corev1.EventSource{Component: "kubehenge-csi-proxy"},
		FirstTimestamp: now, LastTimestamp: now, Count: 1,
	}
	if err := p.Client.Create(ctx, e); err != nil {
		p.Log.Warn("recording an event", "reason", reason, "error", err.Error())
	}
}
