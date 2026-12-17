package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const addressKey, prefixKey = "address", "prefix"

// HoldAddressPath is the admission webhook that keeps an address a VM no machine owns from being
// given to a machine.
const HoldAddressPath = "/hold-address"

const (
	// HeldForVMLabel marks an IPAddress as an address hold, with the ID of the VM that has the address.
	HeldForVMLabel = "kubehenge.dev/held-for-vm"
	// HeldVMNameAnnotation is the name that VM had when the hold was made.
	HeldVMNameAnnotation = "kubehenge.dev/held-vm-name"
	// AddressHeld is the reason of the event on a Cluster whose address was held.
	AddressHeld = "AddressHeld"
)

const (
	// agentReadTimeout bounds one guest agent's answer, agentReadsTotal all of them, and
	// agentReadsParallel how many are asked at once.
	agentReadTimeout   = 3 * time.Second
	agentReadsTotal    = 8 * time.Second
	agentReadsParallel = 16
)

var ipamVersion = schema.GroupVersion{Group: "ipam.cluster.x-k8s.io", Version: "v1beta2"}

func ipamObject(kind string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(ipamVersion.WithKind(kind))
	return u
}

func ipAddressList() *unstructured.UnstructuredList {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(ipamVersion.WithKind("IPAddressList"))
	return l
}

// AddressHolds keeps an address that a running VM reports, where no machine owns the VM, from being
// given to a machine: the address of an IPAddress about to be created is refused and held, and the
// hold, an IPAddress that no claim asked for, ends once the VM is gone or a machine owns it. Every
// answer comes from a fresh read of Proxmox VE, so a restart loses nothing.
type AddressHolds struct {
	Client         client.Client
	ClassNamespace string
	// WorkloadPool is the pool the clusters' own pools nest under.
	WorkloadPool string
	Proxmox      proxmoxReader
	// AgentReads is set where the controller's token may read the guest agents (--boot-logs). Without
	// it nothing is held.
	AgentReads bool
	Events     events.EventRecorder

	// agentWait and totalWait replace agentReadTimeout and agentReadsTotal where set.
	agentWait, totalWait time.Duration
}

var _ admission.Handler = &AddressHolds{}

// vmAddresses is what one VM's guest agent answered.
type vmAddresses struct {
	guest     pveGuest
	addresses []netip.Addr
	err       error
}

// Handle implements admission.Handler, for the creation of an IPAddress of an in-cluster pool.
//
//nolint:gocritic // the signature of admission.Handler
func (h *AddressHolds) Handle(ctx context.Context, req admission.Request) admission.Response {
	if !h.AgentReads {
		return admission.Allowed("")
	}
	ip := &unstructured.Unstructured{}
	if err := json.Unmarshal(req.Object.Raw, &ip.Object); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("reading the IPAddress: %w", err))
	}
	cluster, err := h.clusterOf(ctx, req.Namespace, ip)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	address, _, _ := unstructured.NestedString(ip.Object, "spec", addressKey)
	requested, perr := netip.ParseAddr(address)
	if cluster == nil || perr != nil {
		return admission.Allowed("")
	}
	requested = requested.Unmap()
	unowned, err := h.runningUnowned(ctx)
	if err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	if len(unowned) == 0 {
		return admission.Allowed("")
	}
	total := h.totalWait
	if total == 0 {
		total = agentReadsTotal
	}
	askCtx, cancel := context.WithTimeout(ctx, total)
	defer cancel()
	answers := h.ask(askCtx, unowned)
	if holder := slices.IndexFunc(answers, func(a vmAddresses) bool { return slices.Contains(a.addresses, requested) }); holder >= 0 {
		vm := answers[holder].guest
		if dryRun := req.DryRun != nil && *req.DryRun; !dryRun {
			if err := h.holdAll(ctx, cluster, ip, answers); err != nil {
				return admission.Errored(http.StatusInternalServerError, err)
			}
		}
		return admission.Denied(fmt.Sprintf("%s is in use by VM %d (%s), which no machine of Kubehenge's owns. The address is held until that VM is gone.",
			requested, vm.VMID, vm.Name))
	}
	if askCtx.Err() != nil {
		return admission.Denied("the addresses of the VMs that no machine owns could not all be read in time. Try again shortly.")
	}
	for i := range answers {
		a := &answers[i]
		if a.err != nil && time.Duration(a.guest.Uptime)*time.Second < addressWait {
			return admission.Denied(fmt.Sprintf("VM %d (%s), which no machine owns, is still starting and its addresses are not known yet. Try again shortly.", a.guest.VMID, a.guest.Name))
		}
	}
	return admission.Allowed("")
}

// clusterOf is the Kubehenge cluster the IPAddress's claim is for, nil where there is none.
func (h *AddressHolds) clusterOf(ctx context.Context, namespace string, ip *unstructured.Unstructured) (*clusterv1.Cluster, error) {
	name, _, _ := unstructured.NestedString(ip.Object, "spec", "claimRef", "name")
	if name == "" {
		return nil, nil //nolint:nilnil // no cluster is an answer
	}
	claim := ipamObject("IPAddressClaim")
	if err := h.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, claim); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil //nolint:nilnil // no cluster is an answer
		}
		return nil, fmt.Errorf("reading the claim %s: %w", name, err)
	}
	clusterName := claim.GetLabels()[clusterv1.ClusterNameLabel]
	if clusterName == "" {
		return nil, nil //nolint:nilnil // no cluster is an answer
	}
	c := &clusterv1.Cluster{}
	if err := h.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: clusterName}, c); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil //nolint:nilnil // no cluster is an answer
		}
		return nil, fmt.Errorf("reading the cluster %s: %w", clusterName, err)
	}
	if !Owns(c, h.ClassNamespace) {
		return nil, nil //nolint:nilnil // no cluster is an answer
	}
	return c, nil
}

// runningUnowned lists the running VMs in Kubehenge's pools that no machine owns, from a fresh read.
func (h *AddressHolds) runningUnowned(ctx context.Context) ([]pveGuest, error) {
	var guests []pveGuest
	if err := h.Proxmox.Get(ctx, "/cluster/resources?type=vm", &guests); err != nil {
		return nil, fmt.Errorf("listing the VMs: %w", err)
	}
	own, err := loadOwnership(ctx, h.Client, h.ClassNamespace, h.WorkloadPool)
	if err != nil {
		return nil, err
	}
	running := func(g pveGuest) bool { return g.Status == guestRunning }
	candidates := slices.DeleteFunc(own.unowned(guests, h.WorkloadPool), func(g pveGuest) bool { return !running(g) })
	return h.confirmLive(ctx, own, candidates), nil
}

// confirmLive reads each candidate's own status again, because /cluster/resources lags behind a
// reused VM ID: it keeps the deleted VM's name and state for some seconds. A read that fails keeps
// the candidate as listed.
func (h *AddressHolds) confirmLive(ctx context.Context, own *ownership, candidates []pveGuest) []pveGuest {
	wait := h.agentWait
	if wait == 0 {
		wait = agentReadTimeout
	}
	keep := make([]bool, len(candidates))
	var group errgroup.Group
	group.SetLimit(agentReadsParallel)
	for i, g := range candidates {
		keep[i] = true
		group.Go(func() error {
			readCtx, cancel := context.WithTimeout(ctx, wait)
			defer cancel()
			var live pveGuest
			err := h.Proxmox.Get(readCtx, fmt.Sprintf("/nodes/%s/qemu/%d/status/current", url.PathEscape(g.Node), g.VMID), &live)
			switch {
			case isMissing(err):
				keep[i] = false
			case err == nil:
				g.Name, g.Status, g.Uptime = live.Name, live.Status, live.Uptime
				candidates[i] = g
				keep[i] = g.Status == guestRunning && len(own.unowned([]pveGuest{g}, h.WorkloadPool)) > 0
			}
			return nil
		})
	}
	_ = group.Wait()
	out := candidates[:0]
	for i, g := range candidates {
		if keep[i] {
			out = append(out, g)
		}
	}
	return out
}

// ask reads the addresses of the VMs' guest agents, agentReadsParallel at a time.
func (h *AddressHolds) ask(ctx context.Context, guests []pveGuest) []vmAddresses {
	wait := h.agentWait
	if wait == 0 {
		wait = agentReadTimeout
	}
	answers := make([]vmAddresses, len(guests))
	var group errgroup.Group
	group.SetLimit(agentReadsParallel)
	for i, g := range guests {
		answers[i].guest = g
		if ctx.Err() != nil {
			answers[i].err = ctx.Err()
			continue
		}
		group.Go(func() error {
			readCtx, cancel := context.WithTimeout(ctx, wait)
			defer cancel()
			answers[i].addresses, answers[i].err = guestAddresses(readCtx, h.Proxmox, g.Node, g.VMID)
			return nil
		})
	}
	_ = group.Wait()
	return answers
}

// holdAll holds every address of the VMs that is of the requested address's family and in the
// cluster's node ranges, in the pool the request names.
func (h *AddressHolds) holdAll(ctx context.Context, c *clusterv1.Cluster, refused *unstructured.Unstructured, answers []vmAddresses) error {
	spans, err := NodeAddresses(c)
	if err != nil {
		return err
	}
	requested, _, _ := unstructured.NestedString(refused.Object, "spec", addressKey)
	family, _ := netip.ParseAddr(requested)
	var errs []error
	for i := range answers {
		a := &answers[i]
		for _, addr := range a.addresses {
			if addr.Is4() != family.Unmap().Is4() || !slices.ContainsFunc(spans, func(s [2]netip.Addr) bool {
				return s[0].Is4() == addr.Is4() && addr.Compare(s[0]) >= 0 && addr.Compare(s[1]) <= 0
			}) {
				continue
			}
			errs = append(errs, h.hold(ctx, c, refused, &a.guest, addr))
		}
	}
	return errors.Join(errs...)
}

// hold writes the IPAddress that holds addr for the VM, in the pool of the refused one.
func (h *AddressHolds) hold(ctx context.Context, c *clusterv1.Cluster, refused *unstructured.Unstructured, g *pveGuest, addr netip.Addr) error {
	name := "held-" + strings.NewReplacer(".", "-", ":", "-").Replace(addr.String())
	spec := map[string]any{addressKey: addr.String(), "claimRef": map[string]any{"name": name}}
	for _, field := range []string{prefixKey, "gateway", "poolRef"} {
		if v, found, _ := unstructured.NestedFieldCopy(refused.Object, "spec", field); found {
			spec[field] = v
		}
	}
	ip := ipamObject("IPAddress")
	ip.Object["spec"] = spec
	ip.SetNamespace(refused.GetNamespace())
	ip.SetName(name)
	ip.SetLabels(map[string]string{HeldForVMLabel: strconv.FormatInt(g.VMID, 10)})
	ip.SetAnnotations(map[string]string{HeldVMNameAnnotation: g.Name})
	ip.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: clusterv1.GroupVersion.String(), Kind: clusterSpecKind, Name: c.Name, UID: c.UID,
	}})
	if ip.GetNamespace() == "" {
		ip.SetNamespace(c.Namespace)
	}
	if err := h.Client.Create(ctx, ip); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return fmt.Errorf("holding %s for VM %d: %w", addr, g.VMID, err)
	}
	if h.Events != nil {
		h.Events.Eventf(c, nil, corev1.EventTypeNormal, AddressHeld, "HoldAddress",
			"%s is held for VM %d (%s), which no machine owns. It is released once that VM is gone.", addr, g.VMID, g.Name)
	}
	return nil
}

// release deletes the holds whose VM is gone from the list, has another name now, is owned by a
// machine now, or whose Cluster is being deleted. A list with no VM at all is no list to go by.
func (h *AddressHolds) release(ctx context.Context, guests map[int64]pveGuest) error {
	if len(guests) == 0 {
		return nil
	}
	holds := ipAddressList()
	if err := h.Client.List(ctx, holds, client.HasLabels{HeldForVMLabel}); err != nil {
		return fmt.Errorf("listing the address holds: %w", err)
	}
	if len(holds.Items) == 0 {
		return nil
	}
	own, err := loadOwnership(ctx, h.Client, h.ClassNamespace, h.WorkloadPool)
	if err != nil {
		return err
	}
	var errs []error
	for i := range holds.Items {
		hold := &holds.Items[i]
		vmid, perr := strconv.ParseInt(hold.GetLabels()[HeldForVMLabel], 10, 64)
		if perr != nil {
			continue
		}
		g, found := guests[vmid]
		if found && g.Name == hold.GetAnnotations()[HeldVMNameAnnotation] && own.vms[vmid] != (machineVM{pool: g.Pool, name: g.Name}) &&
			!h.clusterEnding(ctx, hold) {
			continue
		}
		if err := h.Client.Delete(ctx, hold); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("releasing the hold %s: %w", hold.GetName(), err))
		}
	}
	return errors.Join(errs...)
}

// clusterEnding tells whether the hold's Cluster is gone or being deleted.
func (h *AddressHolds) clusterEnding(ctx context.Context, hold *unstructured.Unstructured) bool {
	for _, ref := range hold.GetOwnerReferences() {
		if ref.Kind != "Cluster" {
			continue
		}
		c := &clusterv1.Cluster{}
		err := h.Client.Get(ctx, client.ObjectKey{Namespace: hold.GetNamespace(), Name: ref.Name}, c)
		return apierrors.IsNotFound(err) || err == nil && !c.DeletionTimestamp.IsZero()
	}
	return false
}
