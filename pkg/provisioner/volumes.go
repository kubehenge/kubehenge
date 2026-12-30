package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/csiproxy"
)

const csiDriver = "csi.proxmox.sinextra.dev"

const maxUnused = 256

type Reclaimer struct {
	Client         client.Client
	ClassNamespace string
	Connect        func(token string) (*proxmox.Client, error)
	Mover          Mover
	Remotes        *Remotes
	Interval       time.Duration
}

func (*Reclaimer) NeedLeaderElection() bool { return true }

func (r *Reclaimer) Start(ctx context.Context) error {
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	for {
		r.reclaimAll(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (r *Reclaimer) reclaimAll(ctx context.Context) {
	log := ctrl.LoggerFrom(ctx).WithName("volume-reclaimer")
	clusters := &clusterv1.ClusterList{}
	if err := r.Client.List(ctx, clusters, client.UnsafeDisableDeepCopy); err != nil {
		log.Error(err, "listing clusters")
		return
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if !ownedAndLive(c, r.ClassNamespace) {
			continue
		}
		if err := r.reclaim(ctx, c); err != nil && ctx.Err() == nil {
			logFailure(log, err, "reclaiming released volumes", "cluster", client.ObjectKeyFromObject(c))
		}
	}
}

func (r *Reclaimer) reclaim(ctx context.Context, cluster *clusterv1.Cluster) error {
	stored := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: credentialsSecretName(cluster)}, stored)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the cluster's credentials: %w", err)
	}
	if !isReady(stored) {
		return nil
	}
	creds, err := credentialsFrom(stored)
	if err != nil {
		return err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return err
	}
	if err := r.reclaimIn(ctx, cluster, creds, workload.client); err != nil {
		r.Remotes.forget(cluster)
		return err
	}
	return nil
}

func (r *Reclaimer) reclaimIn(ctx context.Context, cluster *clusterv1.Cluster, creds Credentials, workload client.Client) error {
	pvs := &corev1.PersistentVolumeList{}
	if err := workload.List(ctx, pvs); err != nil {
		return fmt.Errorf("listing persistent volumes: %w", err)
	}
	attachments := &storagev1.VolumeAttachmentList{}
	if err := workload.List(ctx, attachments); err != nil {
		return fmt.Errorf("listing volume attachments: %w", err)
	}
	attached := map[string]bool{}
	for i := range attachments.Items {
		if name := attachments.Items[i].Spec.Source.PersistentVolumeName; name != nil {
			attached[*name] = true
		}
	}
	released, errs := releasedVolumes(pvs.Items, attached, creds.VolumeOwner)
	if len(released) == 0 {
		return errors.Join(errs...)
	}
	copies, err := csiproxy.Copies(ctx, workload)
	if err != nil {
		return fmt.Errorf("in the workload cluster: %w", err)
	}
	var owner *ownerVM
	for _, rv := range released {
		if _, ok := copies[rv.volid]; ok {
			continue
		}
		if owner == nil {
			pve, err := r.Connect(creds.TokenID + "=" + creds.TokenSecret)
			if err != nil {
				return err
			}
			owner = &ownerVM{pve: pve, mover: r.Mover, vmid: creds.VolumeOwner, created: creds.VolumeOwnerNode}
		}
		if err := owner.deleteVolume(ctx, rv.volume); err != nil {
			errs = append(errs, fmt.Errorf("persistent volume %s: %w", rv.pv, err))
			continue
		}
		ctrl.LoggerFrom(ctx).Info("deleted the volume of a released persistent volume", "cluster", client.ObjectKeyFromObject(cluster), "persistentVolume", rv.pv, "volume", rv.volid)
	}
	return errors.Join(errs...)
}

type releasedVolume struct {
	volume

	pv string
}

func releasedVolumes(pvs []corev1.PersistentVolume, attached map[string]bool, owner int) ([]releasedVolume, []error) {
	var out []releasedVolume
	var errs []error
	for i := range pvs {
		pv := &pvs[i]
		if !released(pv) || attached[pv.Name] {
			continue
		}
		v, err := parseVolumeHandle(pv.Spec.CSI.VolumeHandle)
		if err != nil {
			errs = append(errs, fmt.Errorf("persistent volume %s: %w", pv.Name, err))
			continue
		}
		if v.owner == owner {
			out = append(out, releasedVolume{volume: v, pv: pv.Name})
		}
	}
	return out, errs
}

func released(pv *corev1.PersistentVolume) bool {
	return pv.Spec.CSI != nil && pv.Spec.CSI.Driver == csiDriver &&
		pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimDelete &&
		(pv.Status.Phase == corev1.VolumeReleased || pv.Status.Phase == corev1.VolumeFailed)
}

type volume struct {
	node    string
	storage string
	volid   string
	owner   int
}

func parseVolumeHandle(handle string) (volume, error) {
	const fields = 4
	parts := strings.SplitN(handle, "/", fields)
	if len(parts) != fields || parts[2] == "" || parts[3] == "" {
		return volume{}, fmt.Errorf("volume handle %q is not region/zone/storage/volume", handle)
	}
	name := parts[3][strings.LastIndex(parts[3], "/")+1:]
	rest, ok := strings.CutPrefix(name, "vm-")
	if !ok {
		return volume{}, fmt.Errorf("volume %q is not named after its owner VM", parts[3])
	}
	id, _, _ := strings.Cut(rest, "-")
	owner, err := strconv.Atoi(id)
	if err != nil {
		return volume{}, fmt.Errorf("volume %q is not named after its owner VM", parts[3])
	}
	return volume{node: parts[1], storage: parts[2], volid: parts[2] + ":" + parts[3], owner: owner}, nil
}

type Mover interface {
	MoveVolumeOwner(ctx context.Context, vmid int, from, to string) error
	Protect(ctx context.Context, node string, vmid int) error
	Unprotect(ctx context.Context, node string, vmid int) error
}

type ownerVM struct {
	pve           *proxmox.Client
	mover         Mover
	vmid          int
	created       string
	discardUnused bool
	unprotected   bool
}

func (o *ownerVM) deleteVolume(ctx context.Context, v volume) error {
	at, err := locate(ctx, o.pve, o.vmid, o.created)
	if err != nil {
		return err
	}
	if v.node != "" && at != v.node {
		local, err := nodeLocal(ctx, o.pve, v.storage)
		if err != nil {
			return err
		}
		if local {
			if err := o.moveTo(ctx, at, v.node); err != nil {
				return err
			}
			at = v.node
		}
	}
	return o.deleteProtected(ctx, at, v.volid)
}

func (o *ownerVM) deleteProtected(ctx context.Context, node, volid string) error {
	if o.unprotected || o.mover == nil {
		return deleteThroughOwner(ctx, o.pve, node, o.vmid, volid)
	}
	if err := o.mover.Unprotect(ctx, node, o.vmid); err != nil {
		return fmt.Errorf("lifting the protection of owner VM %d: %w", o.vmid, err)
	}
	deleted := deleteThroughOwner(ctx, o.pve, node, o.vmid, volid)
	return errors.Join(deleted, o.mover.Protect(ctx, node, o.vmid))
}

func (o *ownerVM) moveTo(ctx context.Context, from, to string) error {
	path := fmt.Sprintf("/nodes/%s/qemu/%d/config", from, o.vmid)
	config := map[string]any{}
	if err := o.pve.Get(ctx, path, &config); err != nil {
		return fmt.Errorf("reading owner VM %d: %w", o.vmid, err)
	}
	var unused []string
	for k := range config {
		if strings.HasPrefix(k, "unused") {
			unused = append(unused, k)
		}
	}
	if len(unused) > 0 && !o.discardUnused {
		return fmt.Errorf("owner VM %d has unused disks (%s), so it cannot move to node %s", o.vmid, strings.Join(unused, ", "), to)
	}
	if len(unused) > 0 {
		if err := o.pve.Put(ctx, path, map[string]any{"delete": strings.Join(unused, ",")}, nil); err != nil {
			return fmt.Errorf("deleting the unused disks of owner VM %d: %w", o.vmid, err)
		}
	}
	if o.mover == nil {
		return fmt.Errorf("owner VM %d is on node %s, not %s, and nothing may move it", o.vmid, from, to)
	}
	if err := o.mover.MoveVolumeOwner(ctx, o.vmid, from, to); err != nil {
		return fmt.Errorf("moving owner VM %d from node %s to %s: %w", o.vmid, from, to, err)
	}
	return nil
}

func locate(ctx context.Context, pve *proxmox.Client, vmid int, created string) (string, error) {
	vm, listed, err := listedVM(ctx, pve, vmid)
	if err != nil || !listed {
		return created, err
	}
	return vm.Node, nil
}

type resourceVM struct {
	VMID int    `json:"vmid"`
	Node string `json:"node"`
	Pool string `json:"pool"`
}

func listedVM(ctx context.Context, pve *proxmox.Client, vmid int) (resourceVM, bool, error) {
	var vms []resourceVM
	if err := pve.Get(ctx, "/cluster/resources?type=vm", &vms); err != nil {
		return resourceVM{}, false, fmt.Errorf("listing VMs: %w", err)
	}
	for _, vm := range vms {
		if vm.VMID == vmid {
			return vm, true, nil
		}
	}
	return resourceVM{}, false, nil
}

type storageConfig struct {
	Storage string `json:"storage"`
	Content string `json:"content"`
	Nodes   string `json:"nodes"`
	Shared  int    `json:"shared"`
}

func storages(ctx context.Context, pve *proxmox.Client) ([]storageConfig, error) {
	var list []storageConfig
	if err := pve.Get(ctx, "/storage", &list); err != nil {
		return nil, fmt.Errorf("listing storages: %w", err)
	}
	return list, nil
}

func nodeLocal(ctx context.Context, pve *proxmox.Client, storage string) (bool, error) {
	list, err := storages(ctx, pve)
	if err != nil {
		return false, err
	}
	for _, s := range list {
		if s.Storage == storage {
			return s.Shared == 0, nil
		}
	}
	return false, fmt.Errorf("storage %s is not visible to the token", storage)
}

func deleteThroughOwner(ctx context.Context, pve *proxmox.Client, node string, vmid int, volid string) error {
	path := fmt.Sprintf("/nodes/%s/qemu/%d/config", node, vmid)
	config := map[string]any{}
	if err := pve.Get(ctx, path, &config); err != nil {
		return fmt.Errorf("reading owner VM %d: %w", vmid, err)
	}
	key := ""
	for i := range maxUnused {
		k := "unused" + strconv.Itoa(i)
		v, used := config[k]
		if used && v == volid {
			key = k
			break
		}
		if !used && key == "" {
			key = k
		}
	}
	if key == "" {
		return fmt.Errorf("owner VM %d has no free unused disk slot", vmid)
	}
	if config[key] != volid {
		err := pve.Put(ctx, path, map[string]any{key: volid}, nil)
		if isMissing(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("attaching %s to owner VM %d as %s: %w", volid, vmid, key, err)
		}
	}
	if err := pve.Put(ctx, path, map[string]any{"delete": key}, nil); err != nil {
		return fmt.Errorf("deleting %s through owner VM %d: %w", volid, vmid, err)
	}
	return nil
}
