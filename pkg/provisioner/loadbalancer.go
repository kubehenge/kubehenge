package provisioner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	loadBalancerVariable = "loadBalancer"
	metalLB              = "metallb"
	kubeVip              = "kube-vip"
	metalLBNamespace     = "metallb-system"
	kubeVipMetrics       = "127.0.0.1:2113"
	pointToPointBits     = 31
)

const (
	modeL2            = "l2"
	modeBGP           = "bgp"
	maxASN            = 1<<32 - 1
	metalLBPoolName   = "kubehenge"
	controlPlaneLabel = "node-role.kubernetes.io/control-plane"
)

type LoadBalancer struct {
	Enabled        bool     `json:"enabled"`
	Implementation string   `json:"implementation"`
	Mode           string   `json:"mode"`
	Addresses      []string `json:"addresses"`
	BGP            *BGP     `json:"bgp"`
}

type BGP struct {
	ASN           uint32    `json:"asn"`
	Peers         []BGPPeer `json:"peers"`
	Authenticated bool      `json:"authenticated"`
	RouterID      string    `json:"routerID,omitempty"`
}

type BGPPeer struct {
	Address string `json:"address"`
	ASN     uint32 `json:"asn"`
}

func (l LoadBalancer) bgp() bool {
	return l.Mode == modeBGP
}

func (l LoadBalancer) implementation() string {
	return cmp.Or(l.Implementation, metalLB)
}

func loadBalancerProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-load-balancer"
}

func kubeVipProviderProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-load-balancer-ips"
}

func loadBalancerCharts(charts *Charts, lb LoadBalancer) ([]chartProxy, error) {
	spans, err := parseAddresses(lb.Addresses)
	if err != nil {
		return nil, fmt.Errorf("loadBalancer.addresses: %w", err)
	}
	if lb.implementation() == metalLB {
		return []chartProxy{{"load-balancer", metalLB, metalLBNamespace, charts.MetalLB, metalLBValues(lb)}}, nil
	}
	ranges := make([]string, 0, len(spans))
	for _, s := range spans {
		ranges = append(ranges, s.first.String()+"-"+s.last.String())
	}
	return []chartProxy{
		{"load-balancer", kubeVip, metav1.NamespaceSystem, charts.KubeVip, withImage(kubeVipValues(), charts.KubeVipImage)},
		{"load-balancer-ips", "kube-vip-cloud-provider", metav1.NamespaceSystem, charts.KubeVipCloudProvider, map[string]any{
			"cm": map[string]any{"data": map[string]any{"range-global": strings.Join(ranges, ",")}},
			extraArgsKey: map[string]any{
				"leader-elect-lease-duration": leaseDuration,
				"leader-elect-renew-deadline": leaseRenew,
				"leader-elect-retry-period":   leaseRetry,
			},
		}},
	}, nil
}

func withImage(values map[string]any, image Image) map[string]any {
	values["image"] = map[string]any{"repository": image.Registry + "/" + image.Repository, "tag": image.Tag + "@sha256:" + image.Digest}
	return values
}

// The speakers run on the control planes too, which kubeadm labels as excluded from load balancers.
func metalLBValues(lb LoadBalancer) map[string]any {
	values := map[string]any{
		"speaker":    map[string]any{"ignoreExcludeLB": true, "resources": reserved(cpu10m, memory64Mi)},
		"controller": map[string]any{"resources": reserved(cpu10m, memory64Mi)},
		"frrk8s":     map[string]any{"enabled": lb.bgp()},
	}
	if lb.bgp() {
		values["frr-k8s"] = map[string]any{"frrk8s": map[string]any{
			"resources":  frrK8sRequests.controller.values(),
			"frr":        map[string]any{"resources": frrK8sRequests.frr.values()},
			"reloader":   map[string]any{"resources": frrK8sRequests.reloader.values()},
			"frrMetrics": map[string]any{"resources": frrK8sRequests.metrics.values()},
			"frrStatus":  map[string]any{"resources": frrK8sRequests.status.values()},
		}}
	}
	return values
}

type containerRequest struct{ millicores, mebibytes int }

func (r containerRequest) values() map[string]any {
	return reserved(strconv.Itoa(r.millicores)+"m", strconv.Itoa(r.mebibytes)+"Mi")
}

var frrK8sRequests = struct{ controller, frr, reloader, metrics, status containerRequest }{
	controller: containerRequest{10, 32}, frr: containerRequest{10, 64}, reloader: containerRequest{5, 16},
	metrics: containerRequest{5, 16}, status: containerRequest{5, 16},
}

func BGPBackendRequests() (int, int) {
	r := frrK8sRequests
	cpu, memory := 0, 0
	for _, c := range []containerRequest{r.controller, r.frr, r.reloader, r.metrics, r.status, r.controller} {
		cpu += c.millicores
		memory += c.mebibytes
	}
	return cpu, memory
}

func kubeVipValues() map[string]any {
	const on, off = trueText, falseText
	return map[string]any{
		"env": map[string]any{
			"vip_arp": on, "cp_enable": off, "lb_enable": off,
			"svc_enable": on, "svc_election": on, "vip_leaderelection": off,
			"prometheus_server": kubeVipMetrics,
		},
		"resources": reserved(cpu10m, "32Mi"),
	}
}

const (
	metalLBGroup     = "metallb.io"
	l2Advertisement  = "L2Advertisement"
	bgpAdvertisement = "BGPAdvertisement"
	bgpPeerKind      = "BGPPeer"
	metalLBv1        = "v1beta1"
	metalLBv2        = "v1beta2"
)

var metalLBAnnouncers = map[string]string{l2Advertisement: metalLBv1, bgpAdvertisement: metalLBv1, bgpPeerKind: metalLBv2}

func peerName(address string) string {
	return metalLBPoolName + "-peer-" + strings.NewReplacer(".", "-", ":", "-").Replace(address)
}

// The sessions come from the workers only: the control planes' kube-vip peers with the same routers from the same addresses, which most routers refuse twice.
func metalLBPool(spans []addressSpan, lb LoadBalancer) []*unstructured.Unstructured {
	addresses := make([]any, 0, len(spans))
	for _, s := range spans {
		addresses = append(addresses, s.first.String()+"-"+s.last.String())
	}
	const name = metalLBPoolName
	objects := []*unstructured.Unstructured{metalLBObject("IPAddressPool", metalLBv1, name, map[string]any{"addresses": addresses})}
	if !lb.bgp() {
		return append(objects, metalLBObject(l2Advertisement, metalLBv1, name, map[string]any{"ipAddressPools": []any{name}}))
	}
	objects = append(objects, metalLBObject(bgpAdvertisement, metalLBv1, name, map[string]any{"ipAddressPools": []any{name}}))
	if lb.BGP == nil {
		return objects
	}
	for _, p := range lb.BGP.Peers {
		spec := map[string]any{
			"myASN": int64(lb.BGP.ASN), "peerASN": int64(p.ASN), "peerAddress": p.Address,
			"nodeSelectors": []any{map[string]any{matchExpressionsKey: []any{map[string]any{
				"key": controlPlaneLabel, "operator": "DoesNotExist",
			}}}},
		}
		if lb.BGP.Authenticated {
			spec["passwordSecret"] = map[string]any{"name": bgpPeerSecret, "namespace": metalLBNamespace}
		}
		if lb.BGP.RouterID != "" {
			spec["routerID"] = lb.BGP.RouterID
		}
		objects = append(objects, metalLBObject(bgpPeerKind, metalLBv2, peerName(p.Address), spec))
	}
	return objects
}

func metalLBObject(kind, version, name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"kind": kind, apiVersionKey: metalLBGroup + "/" + version,
		"metadata": map[string]any{"name": name, "namespace": metalLBNamespace},
		"spec":     spec,
	}}
}

func (r *Reconciler) reconcileLoadBalancer(ctx context.Context, cluster *clusterv1.Cluster, lb LoadBalancer) (bool, error) {
	if waiting, err := r.afterKubeVip(ctx, cluster, lb); err != nil || waiting {
		return waiting, err
	}
	if !lb.Enabled {
		return false, nil
	}
	spans, err := parseAddresses(lb.Addresses)
	if err != nil {
		return false, fmt.Errorf("loadBalancer.addresses: %w", err)
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	waiting := false
	if lb.implementation() == metalLB {
		if waiting, err = r.applyMetalLB(ctx, cluster, workload.client, spans, lb); err != nil {
			r.Remotes.forget(cluster)
			return false, err
		}
	}
	if err := freeStaleAddresses(ctx, workload.client, spans); err != nil {
		r.Remotes.forget(cluster)
		return false, err
	}
	if distributionOf(cluster) == templates.K3s {
		if err := removeServiceLB(ctx, workload.client); err != nil {
			r.Remotes.forget(cluster)
			return false, err
		}
	}
	return waiting, nil
}

func (r *Reconciler) applyMetalLB(ctx context.Context, cluster *clusterv1.Cluster, workload client.Client, spans []addressSpan, lb LoadBalancer) (bool, error) {
	p, err := r.bgpPassword(ctx, cluster, lb)
	if err != nil || p.state == bgpWaiting {
		return p.state == bgpWaiting, err
	}
	var waiting bool
	if p.state == bgpSigned {
		waiting, err = applyBGPPeerSecret(ctx, workload, p.password)
	} else {
		err = deleteBGPPeerSecret(ctx, workload)
	}
	if err != nil || waiting {
		return waiting, err
	}
	return applyMetalLBPool(ctx, workload, spans, lb)
}

func applyMetalLBPool(ctx context.Context, workload client.Client, spans []addressSpan, lb LoadBalancer) (bool, error) {
	objects := metalLBPool(spans, lb)
	for _, o := range objects {
		err := workload.Apply(ctx, client.ApplyConfigurationFromUnstructured(o), client.FieldOwner(fieldOwner), client.ForceOwnership)
		if meta.IsNoMatchError(err) || apierrors.IsInternalError(err) {
			ctrl.LoggerFrom(ctx).Info("waiting for MetalLB's custom resource definitions and webhook to answer", "error", err.Error())
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("applying MetalLB's %s: %w", o.GetKind(), err)
		}
	}
	return false, pruneMetalLB(ctx, workload, objects)
}

func pruneMetalLB(ctx context.Context, workload client.Client, keep []*unstructured.Unstructured) error {
	for kind, version := range metalLBAnnouncers {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(schema.GroupVersionKind{Group: metalLBGroup, Version: version, Kind: kind + "List"})
		if err := workload.List(ctx, list, client.InNamespace(metalLBNamespace)); err != nil {
			if meta.IsNoMatchError(err) {
				continue
			}
			return fmt.Errorf("listing MetalLB's %ss: %w", kind, err)
		}
		for i := range list.Items {
			o := &list.Items[i]
			if !strings.HasPrefix(o.GetName(), metalLBPoolName) || slices.ContainsFunc(keep, func(k *unstructured.Unstructured) bool {
				return k.GetKind() == kind && k.GetName() == o.GetName()
			}) {
				continue
			}
			if err := workload.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("deleting MetalLB's %s %s: %w", kind, o.GetName(), err)
			}
		}
	}
	return nil
}

const (
	kubeVipImplementation = "implementation"
	kubeVipAddresses      = "kube-vip.io/loadbalancerIPs"
)

const (
	kubeVipServicesAnnotation = "kubehenge.dev/kube-vip-services"
	loadBalancerCleanup       = "service.kubernetes.io/load-balancer-cleanup"
	kubeVipProvider           = "kube-vip-cloud-provider"
)

// Nothing else lifts the provider's finalizer from its Services, so they could never be deleted.
func (r *Reconciler) afterKubeVip(ctx context.Context, cluster *clusterv1.Cluster, lb LoadBalancer) (bool, error) {
	running := lb.Enabled && lb.implementation() == kubeVip
	_, marked := cluster.Annotations[kubeVipServicesAnnotation]
	if running == marked {
		return false, nil
	}
	if !running {
		waiting, err := r.releaseKubeVipServices(ctx, cluster)
		if waiting {
			ctrl.LoggerFrom(ctx).Info("waiting for kube-vip's cloud provider to go from the cluster")
		}
		if err != nil || waiting {
			return waiting, err
		}
	}
	patch := client.MergeFrom(cluster.DeepCopy())
	if running {
		if cluster.Annotations == nil {
			cluster.Annotations = map[string]string{}
		}
		cluster.Annotations[kubeVipServicesAnnotation] = trueText
	} else {
		delete(cluster.Annotations, kubeVipServicesAnnotation)
	}
	if err := r.Client.Patch(ctx, cluster, patch); err != nil {
		return false, fmt.Errorf("marking whether kube-vip handles the cluster's Services: %w", err)
	}
	return false, nil
}

func (r *Reconciler) releaseKubeVipServices(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return false, err
	}
	provider := &metav1.PartialObjectMetadata{}
	provider.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("Deployment"))
	err = workload.client.Get(ctx, client.ObjectKey{Namespace: metav1.NamespaceSystem, Name: kubeVipProvider}, provider)
	if err == nil {
		return true, nil
	}
	if !apierrors.IsNotFound(err) {
		r.Remotes.forget(cluster)
		return false, fmt.Errorf("looking for kube-vip's cloud provider: %w", err)
	}
	services := &corev1.ServiceList{}
	if err := workload.client.List(ctx, services, client.MatchingLabels{kubeVipImplementation: kubeVip}); err != nil {
		r.Remotes.forget(cluster)
		return false, fmt.Errorf("listing the Services kube-vip gave addresses: %w", err)
	}
	for i := range services.Items {
		s := &services.Items[i]
		patch := client.MergeFromWithOptions(s.DeepCopy(), client.MergeFromWithOptimisticLock{})
		if !controllerutil.RemoveFinalizer(s, loadBalancerCleanup) {
			continue
		}
		if err := workload.client.Patch(ctx, s, patch); err != nil && !apierrors.IsNotFound(err) {
			r.Remotes.forget(cluster)
			return false, fmt.Errorf("releasing Service %s/%s: %w", s.Namespace, s.Name, err)
		}
	}
	return false, nil
}

// kube-vip's cloud provider never takes back an address it has recorded.
func freeStaleAddresses(ctx context.Context, workload client.Client, spans []addressSpan) error {
	services := &corev1.ServiceList{}
	if err := workload.List(ctx, services, client.MatchingLabels{kubeVipImplementation: kubeVip}); err != nil {
		return fmt.Errorf("listing the Services kube-vip gave addresses: %w", err)
	}
	free := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"`+kubeVipImplementation+`":null},`+
		`"annotations":{"`+kubeVipAddresses+`":null}},"spec":{"loadBalancerIP":null}}`))
	for i := range services.Items {
		s := &services.Items[i]
		if inSpans(spans, s.Spec.LoadBalancerIP) && allInSpans(spans, s.Annotations[kubeVipAddresses]) {
			continue
		}
		if err := workload.Patch(ctx, s, free); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("freeing Service %s/%s's address: %w", s.Namespace, s.Name, err)
		}
	}
	return nil
}

func inSpans(spans []addressSpan, address string) bool {
	if address == "" {
		return true
	}
	a, err := netip.ParseAddr(strings.TrimSpace(address))
	return err == nil && slices.ContainsFunc(spans, func(s addressSpan) bool { return s.overlaps(addressSpan{a, a}) })
}

func allInSpans(spans []addressSpan, addresses string) bool {
	for a := range strings.SplitSeq(addresses, ",") {
		if !inSpans(spans, a) {
			return false
		}
	}
	return true
}

type addressSpan struct{ first, last netip.Addr }

func (s addressSpan) String() string {
	if s.first == s.last {
		return s.first.String()
	}
	return s.first.String() + "-" + s.last.String()
}

func (s addressSpan) overlaps(o addressSpan) bool {
	return s.first.Compare(o.last) <= 0 && o.first.Compare(s.last) <= 0
}

func parseAddresses(entries []string) ([]addressSpan, error) {
	spans := make([]addressSpan, 0, len(entries))
	for _, e := range entries {
		s, err := parseSpan(strings.TrimSpace(e))
		if err != nil {
			return nil, err
		}
		spans = append(spans, s)
	}
	return spans, nil
}

func parseSpan(e string) (addressSpan, error) {
	if from, to, ok := strings.Cut(e, "-"); ok {
		first, err1 := netip.ParseAddr(strings.TrimSpace(from))
		last, err2 := netip.ParseAddr(strings.TrimSpace(to))
		if err1 != nil || err2 != nil || first.Is4() != last.Is4() || last.Less(first) || first.Zone() != "" || last.Zone() != "" {
			return addressSpan{}, fmt.Errorf("%q is not a range of addresses of one family, first to last", e)
		}
		return addressSpan{first, last}, nil
	}
	if strings.Contains(e, "/") {
		p, err := netip.ParsePrefix(e)
		if err != nil {
			return addressSpan{}, fmt.Errorf("%q is not a network", e)
		}
		p = p.Masked()
		return addressSpan{p.Addr(), lastAddress(p)}, nil
	}
	a, err := netip.ParseAddr(e)
	if err != nil || a.Zone() != "" {
		return addressSpan{}, fmt.Errorf("%q is not an address", e)
	}
	return addressSpan{a, a}, nil
}

type clusterAddresses struct {
	segment  string
	routed   bool
	subnets  []nodeSubnet
	machines []addressSpan
	endpoint addressSpan
	services []addressSpan
}

func addressesOf(cluster *clusterv1.Cluster) (clusterAddresses, error) {
	var a clusterAddresses
	network, err := variable[nodeNetwork](cluster, networkVariable)
	if err != nil {
		return a, err
	}
	a.segment = fmt.Sprintf("%s/%d", network.Bridge, network.VLAN)
	if a.subnets, err = network.subnets(); err != nil {
		return a, err
	}
	for _, s := range a.subnets {
		machines, perr := parseAddresses(network.of(s.family).Addrs)
		if perr != nil {
			return a, unreadable{fmt.Errorf("%s.addresses: %w", familyPath(s.family), perr)}
		}
		a.machines = append(a.machines, machines...)
	}
	endpoint, err := variable[string](cluster, "controlPlaneEndpoint")
	if err != nil {
		return a, err
	}
	if a.endpoint, err = parseSpan(endpoint); err != nil {
		return a, fmt.Errorf("controlPlaneEndpoint: %w", err)
	}
	lb, _, err := optionalVariable[LoadBalancer](cluster, loadBalancerVariable)
	if err != nil {
		return a, err
	}
	a.routed = lb.bgp()
	if lb.Enabled {
		if a.services, err = parseAddresses(lb.Addresses); err != nil {
			return a, unreadable{fmt.Errorf("loadBalancer.addresses: %w", err)}
		}
	}
	return a, nil
}

type unreadable struct{ error }

func checkAddresses(cluster *clusterv1.Cluster, others []clusterv1.Cluster) error {
	own, err := addressesOf(cluster)
	if err != nil {
		lb, _, lbErr := optionalVariable[LoadBalancer](cluster, loadBalancerVariable)
		if lbErr != nil || lb.Enabled || errors.As(err, new(unreadable)) {
			return err
		}
		return nil
	}
	problems := own.problems()
	for i := range others {
		o := &others[i]
		if o.Namespace == cluster.Namespace && o.Name == cluster.Name {
			continue
		}
		theirs, err := addressesOf(o)
		if err != nil || theirs.segment != own.segment {
			continue
		}
		problems = append(problems, own.clashes(o.Namespace+"/"+o.Name, &theirs)...)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, ", "))
	}
	return nil
}

func (a *clusterAddresses) problems() []string {
	var problems []string
	for _, m := range a.machines {
		if n, ok := subnetOf(a.subnets, m.first); ok && (!n.prefix.Contains(m.first) || !n.prefix.Contains(m.last)) {
			problems = append(problems, fmt.Sprintf("node addresses %s are outside the network %s of the gateway %s. Check the gateway and the prefix", m, n.prefix, n.gateway))
		}
		if m.overlaps(a.endpoint) {
			problems = append(problems, fmt.Sprintf("control-plane endpoint %s is inside node addresses %s", a.endpoint, m))
		}
	}
	primary := a.subnets[0]
	switch {
	case familyOf(a.endpoint.first) != primary.family:
		problems = append(problems, fmt.Sprintf("control-plane endpoint %s is %s, and the cluster's first family is %s. Give it a %s address",
			a.endpoint, familyOf(a.endpoint.first), primary.family, primary.family))
	case !a.routed && !primary.prefix.Contains(a.endpoint.first):
		problems = append(problems, fmt.Sprintf("control-plane endpoint %s is outside the network %s", a.endpoint, primary.prefix))
	case a.endpoint.first == primary.gateway:
		problems = append(problems, fmt.Sprintf("control-plane endpoint %s is the gateway", a.endpoint))
	}
	return append(problems, a.serviceProblems()...)
}

func (a *clusterAddresses) serviceProblems() []string {
	var problems []string
	for i, s := range a.services {
		n, ok := subnetOf(a.subnets, s.first)
		if !ok {
			problems = append(problems, fmt.Sprintf("load-balancer addresses %s are %s, which the cluster's nodes do not have", s, familyOf(s.first)))
			continue
		}
		if !a.routed && (!n.prefix.Contains(s.first) || !n.prefix.Contains(s.last)) {
			problems = append(problems, fmt.Sprintf("load-balancer addresses %s are outside the network %s", s, n.prefix))
		}
		problems = append(problems, a.taken(s, n)...)
		for _, t := range a.services[i+1:] {
			if s.overlaps(t) {
				problems = append(problems, fmt.Sprintf("load-balancer addresses %s and %s overlap", s, t))
			}
		}
	}
	return problems
}

func (a *clusterAddresses) taken(s addressSpan, n nodeSubnet) []string {
	var problems []string
	if s.overlaps(addressSpan{n.gateway, n.gateway}) {
		problems = append(problems, fmt.Sprintf("load-balancer addresses %s include the gateway %s", s, n.gateway))
	}
	for _, reserved := range reservedAddresses(n.prefix) {
		if !s.overlaps(addressSpan{reserved, reserved}) {
			continue
		}
		what := "the network or broadcast address"
		if n.family == familyIPv6 {
			what = "the network's subnet-router anycast address"
		}
		problems = append(problems, fmt.Sprintf("load-balancer addresses %s include %s %s", s, what, reserved))
	}
	if s.overlaps(a.endpoint) {
		problems = append(problems, fmt.Sprintf("load-balancer addresses %s include the control-plane endpoint %s", s, a.endpoint))
	}
	for _, m := range a.machines {
		if s.overlaps(m) {
			problems = append(problems, fmt.Sprintf("load-balancer addresses %s overlap node addresses %s", s, m))
		}
	}
	return problems
}

func (a *clusterAddresses) clashes(name string, theirs *clusterAddresses) []string {
	var problems []string
	taken := slices.Concat([]addressSpan{theirs.endpoint}, theirs.machines, theirs.services)
	for _, s := range a.services {
		for _, t := range taken {
			if s.overlaps(t) {
				problems = append(problems, fmt.Sprintf("load-balancer addresses %s overlap %s of cluster %s", s, t, name))
			}
		}
	}
	mine := slices.Concat([]addressSpan{a.endpoint}, a.machines)
	for _, m := range mine {
		for _, t := range slices.Concat([]addressSpan{theirs.endpoint}, theirs.machines) {
			if m.overlaps(t) {
				problems = append(problems, fmt.Sprintf("addresses %s overlap %s of cluster %s", m, t, name))
			}
		}
	}
	for _, s := range theirs.services {
		for _, m := range mine {
			if s.overlaps(m) {
				problems = append(problems, fmt.Sprintf("addresses %s overlap load-balancer addresses %s of cluster %s", m, s, name))
			}
		}
	}
	return problems
}

func AddressSpans(entries []string) ([][2]netip.Addr, error) {
	spans, err := parseAddresses(entries)
	if err != nil {
		return nil, err
	}
	out := make([][2]netip.Addr, 0, len(spans))
	for _, s := range spans {
		out = append(out, [2]netip.Addr{s.first, s.last})
	}
	return out, nil
}

func TakenAddresses(clusters []clusterv1.Cluster, bridge string, vlan int) [][2]netip.Addr {
	segment := fmt.Sprintf("%s/%d", bridge, vlan)
	var taken [][2]netip.Addr
	for i := range clusters {
		a, err := addressesOf(&clusters[i])
		if err != nil || a.segment != segment {
			continue
		}
		for _, s := range slices.Concat([]addressSpan{a.endpoint}, a.machines, a.services) {
			taken = append(taken, [2]netip.Addr{s.first, s.last})
		}
	}
	return taken
}

func NodeAddresses(c *clusterv1.Cluster) ([][2]netip.Addr, error) {
	a, err := addressesOf(c)
	if err != nil {
		return nil, err
	}
	spans := make([][2]netip.Addr, 0, len(a.machines))
	for _, s := range a.machines {
		spans = append(spans, [2]netip.Addr{s.first, s.last})
	}
	return spans, nil
}

func addressesChanged(old, c *clusterv1.Cluster) bool {
	if old == nil {
		return true
	}
	for _, name := range []string{networkVariable, "controlPlaneEndpoint", loadBalancerVariable} {
		was, _, err1 := optionalVariable[json.RawMessage](old, name)
		is, _, err2 := optionalVariable[json.RawMessage](c, name)
		if err1 != nil || err2 != nil || !bytes.Equal(was, is) {
			return true
		}
	}
	return false
}

func (h *Hooks) checkAddresses(ctx context.Context, cluster *clusterv1.Cluster) error {
	clusters := &clusterv1.ClusterList{}
	if err := h.Reader.List(ctx, clusters); err != nil {
		return fmt.Errorf("listing the clusters: %w", err)
	}
	return joinProblems(checkAddresses(cluster, clusters.Items), h.checkManagement(ctx, cluster))
}

func joinProblems(a, b error) error {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return fmt.Errorf("%w, %w", a, b)
}

// Talos has no place for kube-vip as a static pod: it holds its virtual IP with its own layer 2 election.
func checkBGP(c *clusterv1.Cluster) error {
	lb, _, err := optionalVariable[LoadBalancer](c, loadBalancerVariable)
	if err != nil || !lb.bgp() {
		return err
	}
	var problems []string
	if isTalos(c) {
		problems = append(problems, "BGP is not available on Talos clusters: Talos holds the control-plane address with its own layer 2 election and has no BGP option")
	}
	if lb.Enabled && lb.implementation() == kubeVip {
		problems = append(problems, "BGP needs MetalLB: kube-vip's load balancer answers by ARP only")
	}
	if lb.Enabled && len(c.Spec.Topology.Workers.MachineDeployments) == 0 {
		problems = append(problems, "BGP load balancing needs worker nodes: MetalLB peers from workers only, as kube-vip already holds the control-plane address from the control planes' addresses to the same routers")
	}
	problems = append(problems, bgpSettingProblems(c, &lb)...)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, ", "))
	}
	return nil
}

func sameAddress(text string, a netip.Addr) bool {
	e, err := netip.ParseAddr(strings.TrimSpace(text))
	return err == nil && e.Unmap() == a.Unmap()
}

func bgpSettingProblems(c *clusterv1.Cluster, lb *LoadBalancer) []string {
	if lb.BGP == nil {
		return []string{"BGP needs bgp settings: the cluster's ASN and at least one router"}
	}
	var problems []string
	if lb.BGP.ASN == 0 {
		problems = append(problems, fmt.Sprintf("the cluster's ASN 0 is outside 1 to %d", uint32(maxASN)))
	}
	if len(lb.BGP.Peers) == 0 {
		problems = append(problems, "BGP needs at least one router to peer with")
	}
	endpoint, _ := variable[string](c, "controlPlaneEndpoint")
	pool, _ := parseAddresses(lb.Addresses)
	families := clusterFamilies(c)
	if id := lb.BGP.RouterID; id != "" {
		if a, err := netip.ParseAddr(id); err != nil || !a.Is4() || a.IsUnspecified() {
			problems = append(problems, fmt.Sprintf("router id %q is not a dotted 32-bit id other than 0.0.0.0, such as 10.0.0.1", id))
		}
	} else if !slices.Contains(families, familyIPv4) {
		problems = append(problems, "BGP on an IPv6-only cluster needs bgp.routerID: a router id is a dotted 32-bit id, and the nodes have no IPv4 address to take theirs from. Set one, such as 10.0.0.1")
	}
	seen := map[netip.Addr]bool{}
	for _, p := range lb.BGP.Peers {
		a, err := netip.ParseAddr(strings.TrimSpace(p.Address))
		if err != nil || a.Zone() != "" {
			problems = append(problems, fmt.Sprintf("router %q is not an IP address", p.Address))
			continue
		}
		if !slices.Contains(families, familyOf(a)) {
			problems = append(problems, fmt.Sprintf("router %s is %s, which the cluster's nodes do not have", a, familyOf(a)))
		}
		announced := func(a netip.Addr) bool { return sameAddress(endpoint, a) || (lb.Enabled && inSpans(pool, a.String())) }
		problems = append(problems, peerProblems(a, p.ASN, seen, announced)...)
		seen[a] = true
	}
	return problems
}

func peerProblems(a netip.Addr, asn uint32, seen map[netip.Addr]bool, announced func(netip.Addr) bool) []string {
	var problems []string
	if asn == 0 {
		problems = append(problems, fmt.Sprintf("router %s: ASN 0 is outside 1 to %d", a, uint32(maxASN)))
	}
	if seen[a] {
		problems = append(problems, fmt.Sprintf("router %s is listed twice", a))
	}
	if announced(a) {
		problems = append(problems, fmt.Sprintf("router %s is an address the cluster announces", a))
	}
	return problems
}

const k3sServiceLB = "svccontroller.k3s.cattle.io/svcname"

// k3s cleans up after servicelb only where it still runs its cloud provider, which these clusters do not.
func removeServiceLB(ctx context.Context, workload client.Client) error {
	daemonSets := &metav1.PartialObjectMetadata{}
	daemonSets.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("DaemonSet"))
	if err := workload.DeleteAllOf(ctx, daemonSets, client.InNamespace(metav1.NamespaceSystem), client.HasLabels{k3sServiceLB}); err != nil {
		return fmt.Errorf("removing servicelb's DaemonSets: %w", err)
	}
	return nil
}
