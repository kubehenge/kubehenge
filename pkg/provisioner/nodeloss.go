package provisioner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const capmoxFinalizer = "proxmoxmachine.infrastructure.cluster.x-k8s.io"

const MachineReleasedReason = "NodeGone"

const MachineForgetRefusedReason = "ForgetRefused"

const MachineDeletionStalledCondition = "MachineDeletionStalled"

const ForgetAnnotation = "kubehenge.dev/forget-machine"

const ForgetRefusedAnnotation = "kubehenge.dev/forget-refused"

const DeletionStallAfter = 20 * time.Minute

var proxmoxClusterListGVK = schema.GroupVersionKind{Group: infrastructureGroup, Version: proxmoxMachineVersion, Kind: "ProxmoxClusterList"}

type deletingMachine struct {
	m      *clusterv1.Machine
	pm     *unstructured.Unstructured
	vmid   int64
	guest  pveGuest
	listed bool
	haHeld bool
}

func (w *VMWatch) settleDeletingMachines(ctx context.Context, c *clusterv1.Cluster, look *vmLook) error {
	stuck, err := w.deletingMachines(ctx, c, look)
	if err != nil {
		return err
	}
	var errs []error
	for i := range stuck {
		d := &stuck[i]
		switch {
		case d.haHeld && d.m.Annotations[ForgetAnnotation] == "":
			errs = append(errs, w.markStalled(ctx, d, look))
		case !d.haHeld && look.goneGuest(d.vmid):
			errs = append(errs, w.forget(ctx, c, d, fmt.Sprintf("Proxmox VE node %s has left the cluster", d.guest.Node)))
		case d.m.Annotations[ForgetAnnotation] != "":
			errs = append(errs, w.answerForget(ctx, c, d, look))
		default:
			errs = append(errs, w.markStalled(ctx, d, look))
		}
	}
	return errors.Join(errs...)
}

func (w *VMWatch) deletingMachines(ctx context.Context, c *clusterv1.Cluster, look *vmLook) ([]deletingMachine, error) {
	if w.Cache != nil {
		var cached clusterv1.MachineList
		if err := w.Cache.List(ctx, &cached, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
			return nil, fmt.Errorf("listing the cluster's machines: %w", err)
		}
		if !slices.ContainsFunc(cached.Items, func(m clusterv1.Machine) bool { return !m.DeletionTimestamp.IsZero() }) {
			return nil, nil
		}
	}
	var machines clusterv1.MachineList
	if err := w.Client.List(ctx, &machines, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil, fmt.Errorf("listing the cluster's machines: %w", err)
	}
	pms := proxmoxMachineList()
	if err := w.Client.List(ctx, pms, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil, fmt.Errorf("listing the cluster's ProxmoxMachines: %w", err)
	}
	byName := make(map[string]*unstructured.Unstructured, len(pms.Items))
	for i := range pms.Items {
		byName[pms.Items[i].GetName()] = &pms.Items[i]
	}
	var out []deletingMachine
	for i := range machines.Items {
		m := &machines.Items[i]
		pm := byName[m.Spec.InfrastructureRef.Name]
		if m.DeletionTimestamp.IsZero() || pm == nil {
			continue
		}
		pmDeleting := !pm.GetDeletionTimestamp().IsZero() && slices.Contains(pm.GetFinalizers(), capmoxFinalizer)
		haHeld := !pmDeleting && m.Annotations[HAHook] != ""
		if !pmDeleting && !haHeld {
			continue
		}
		vmid, found, _ := unstructured.NestedInt64(pm.Object, "spec", "virtualMachineID")
		if !found {
			continue
		}
		g, listed := look.guests[vmid]
		out = append(out, deletingMachine{m: m, pm: pm, vmid: vmid, guest: g, listed: listed, haHeld: haHeld})
	}
	return out, nil
}

func forgetRefusal(d *deletingMachine, look *vmLook, now time.Time) string {
	if d.m.DeletionTimestamp.IsZero() {
		return "the machine is not being deleted"
	}
	if age := now.Sub(d.m.DeletionTimestamp.Time); age < DeletionStallAfter {
		return fmt.Sprintf("the machine has been deleting for only %s, and capmox may still finish", age.Round(time.Second))
	}
	if d.haHeld {
		return fmt.Sprintf("VM %d is still an HA resource. Remove it from HA first", d.vmid)
	}
	if d.listed && look.nodes[d.guest.Node] == nodeOnline && d.guest.Status != guestStopped {
		return fmt.Sprintf("VM %d is %s on node %s, which answers. Stop it first", d.vmid, d.guest.Status, d.guest.Node)
	}
	return ""
}

func stalledWhy(d *deletingMachine, look *vmLook) string {
	switch {
	case d.haHeld:
		return fmt.Sprintf("waiting for Kubehenge to take VM %d out of Proxmox VE HA", d.vmid)
	case !d.listed:
		return fmt.Sprintf("VM %d is not listed in Proxmox VE, or not by this token. capmox cannot find it to destroy it", d.vmid)
	case look.noQuorum:
		return "Proxmox VE has no quorum, so it cannot change VMs"
	case look.maintenance[d.guest.Node]:
		return fmt.Sprintf("Proxmox VE node %s is in maintenance, so capmox waits for it", d.guest.Node)
	case look.nodes[d.guest.Node] != nodeOnline:
		return fmt.Sprintf("Proxmox VE node %s is %s, so capmox waits for it to return", d.guest.Node, look.nodes[d.guest.Node])
	case d.guest.Lock != "":
		return fmt.Sprintf("VM %d on node %s holds the lock %q, such as a backup or snapshot holds, so capmox waits for it to go", d.vmid, d.guest.Node, d.guest.Lock)
	default:
		return fmt.Sprintf("capmox does not destroy VM %d though node %s answers (VM %s). See the ProxmoxMachine's conditions and capmox's log", d.vmid, d.guest.Node, d.guest.Status)
	}
}

func (w *VMWatch) markStalled(ctx context.Context, d *deletingMachine, look *vmLook) error {
	if w.now().Sub(d.m.DeletionTimestamp.Time) < DeletionStallAfter {
		return nil
	}
	before := d.m.DeepCopy()
	meta.SetStatusCondition(&d.m.Status.Conditions, metav1.Condition{
		Type: MachineDeletionStalledCondition, Status: metav1.ConditionTrue, Reason: "WaitingOnProxmoxVE", Message: stalledWhy(d, look),
	})
	if equalConditions(before.Status.Conditions, d.m.Status.Conditions) {
		return nil
	}
	if err := w.Client.Status().Patch(ctx, d.m, client.MergeFrom(before)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("saying why machine %s is stuck deleting: %w", d.m.Name, err)
	}
	return nil
}

func equalConditions(a, b []metav1.Condition) bool {
	return slices.EqualFunc(a, b, func(x, y metav1.Condition) bool {
		return x.Type == y.Type && x.Status == y.Status && x.Reason == y.Reason && x.Message == y.Message
	})
}

func (w *VMWatch) answerForget(ctx context.Context, c *clusterv1.Cluster, d *deletingMachine, look *vmLook) error {
	var refusal string
	if asked := d.m.Annotations[ForgetAnnotation]; asked != d.m.Name {
		refusal = fmt.Sprintf("the request names %q, not the machine %q", asked, d.m.Name)
	} else {
		refusal = forgetRefusal(d, look, w.now())
	}
	if refusal == "" {
		return w.forget(ctx, c, d, "an administrator asked to forget it")
	}
	before := d.m.DeepCopy()
	delete(d.m.Annotations, ForgetAnnotation)
	d.m.Annotations[ForgetRefusedAnnotation] = refusal
	if err := w.Client.Patch(ctx, d.m, client.MergeFrom(before)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("refusing to forget machine %s: %w", d.m.Name, err)
	}
	if w.Events != nil {
		w.Events.Eventf(c, nil, corev1.EventTypeWarning, MachineForgetRefusedReason, "WatchVMs", "Machine %s was not forgotten: %s.", d.m.Name, refusal)
	}
	return nil
}

func (w *VMWatch) forget(ctx context.Context, c *clusterv1.Cluster, d *deletingMachine, why string) error {
	before := d.pm.DeepCopy()
	controllerutil.RemoveFinalizer(d.pm, capmoxFinalizer)
	if err := w.Client.Patch(ctx, d.pm, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("letting go of machine %s: %w", d.m.Name, err)
	}
	if w.Events != nil {
		w.Events.Eventf(c, nil, corev1.EventTypeWarning, MachineReleasedReason, "WatchVMs",
			"Machine %s was deleted without destroying VM %d, because %s. Remove the VM's configuration from Proxmox VE if it is still listed.", d.m.Name, d.vmid, why)
	}
	return w.forgetLocation(ctx, c, d.m.Name)
}

func (w *VMWatch) forgetLocation(ctx context.Context, c *clusterv1.Cluster, machine string) error {
	pcs := &unstructured.UnstructuredList{}
	pcs.SetGroupVersionKind(proxmoxClusterListGVK)
	if err := w.Client.List(ctx, pcs, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return fmt.Errorf("listing the cluster's ProxmoxClusters: %w", err)
	}
	var errs []error
	for i := range pcs.Items {
		pc := &pcs.Items[i]
		before := pc.DeepCopy()
		if !dropLocation(pc, machine) {
			continue
		}
		if err := w.Client.Status().Patch(ctx, pc, client.MergeFrom(before)); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("removing machine %s from the node locations of %s: %w", machine, pc.GetName(), err))
		}
	}
	return errors.Join(errs...)
}

func dropLocation(pc *unstructured.Unstructured, machine string) bool {
	dropped := false
	for _, role := range []string{roleControlPlane, "workers"} {
		path := []string{"status", "nodeLocations", role}
		locations, found, _ := unstructured.NestedSlice(pc.Object, path...)
		if !found {
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(locations), func(l any) bool { return locatedMachine(l) == machine })
		if len(kept) != len(locations) {
			dropped = true
			_ = unstructured.SetNestedSlice(pc.Object, kept, path...)
		}
	}
	return dropped
}

func locatedMachine(l any) string {
	entry, ok := l.(map[string]any)
	if !ok {
		return ""
	}
	name, _, _ := unstructured.NestedString(entry, "machine", "name")
	return name
}
