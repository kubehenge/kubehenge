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

const HoldAddressPath = "/hold-address"

const (
	HeldForVMLabel       = "kubehenge.dev/held-for-vm"
	HeldVMNameAnnotation = "kubehenge.dev/held-vm-name"
	AddressHeld          = "AddressHeld"
)

const (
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

type AddressHolds struct {
	Client         client.Client
	ClassNamespace string
	WorkloadPool   string
	Proxmox        proxmoxReader
	AgentReads     bool
	Events         events.EventRecorder
	Location       string
	Locations      *Installations

	agentWait, totalWait time.Duration
}

var _ admission.Handler = &AddressHolds{}

type vmAddresses struct {
	guest     pveGuest
	addresses []netip.Addr
	err       error
}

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
	if h, err = h.at(ctx, cluster); err != nil {
		return admission.Errored(http.StatusInternalServerError, err)
	}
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
	stillStarting := func(a vmAddresses) bool {
		return a.err != nil && time.Duration(a.guest.Uptime)*time.Second < addressWait
	}
	if i := slices.IndexFunc(answers, stillStarting); i >= 0 {
		starting := answers[i].guest
		return admission.Denied(fmt.Sprintf("VM %d (%s), which no machine owns, is still starting and its addresses are not known yet. Try again shortly.", starting.VMID, starting.Name))
	}
	return admission.Allowed("")
}

func (h *AddressHolds) at(ctx context.Context, c *clusterv1.Cluster) (*AddressHolds, error) {
	if c == nil || h.Locations == nil {
		return h, nil
	}
	id, err := locationID(c)
	if err != nil || id == FirstLocation {
		return h, err
	}
	inst, err := h.Locations.Of(ctx, id)
	if err != nil {
		return h, err
	}
	return inst.Holds, nil
}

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
	labels := map[string]string{HeldForVMLabel: strconv.FormatInt(g.VMID, 10)}
	if h.Location != "" {
		labels[LocationLabel] = h.Location
	}
	ip.SetNamespace(refused.GetNamespace())
	ip.SetName(name)
	ip.SetLabels(labels)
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
		if perr != nil || hold.GetLabels()[LocationLabel] != h.Location {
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
