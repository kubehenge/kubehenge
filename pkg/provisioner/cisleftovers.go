package provisioner

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// rke2PolicyAnnotation marks, under its own name or as a prefix, the network policies RKE2's CIS
// profile wrote and the namespaces it wrote them in, which it skips while they have the mark.
const rke2PolicyAnnotation = "np.rke2.io"

func fromRKE2Profile(annotation string) bool {
	return annotation == rke2PolicyAnnotation || strings.HasPrefix(annotation, rke2PolicyAnnotation+"/")
}

func markedByRKE2(o metav1.Object) bool {
	for a := range o.GetAnnotations() {
		if fromRKE2Profile(a) {
			return true
		}
	}
	return false
}

// RKE2 writes this one with canal under its CIS profile, unmarked: it admits only the nodes' flannel addresses.
const flannelHostPolicy = "rke2-flannel-host-networking"

// removeCISLeftovers takes out of an RKE2 cluster without CIS hardening what stays in it after the
// hardening is switched off: RKE2 removes none of what its CIS profile wrote.
func (r *Reconciler) removeCISLeftovers(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) error {
	if addons.CIS || distributionOf(cluster) != templates.RKE2 ||
		!meta.IsStatusConditionTrue(cluster.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition) {
		return nil
	}
	if hardened, err := r.hardenedControlPlane(ctx, cluster); err != nil || hardened {
		return err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return err
	}
	if err = removeRKE2Profile(ctx, workload.client); err != nil {
		r.Remotes.forget(cluster)
		return fmt.Errorf("removing what CIS hardening left in the cluster: %w", err)
	}
	return nil
}

// hardenedControlPlane reports whether a server may still run with RKE2's CIS profile, and so write its
// policies again.
func (r *Reconciler) hardenedControlPlane(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	mapper := r.Client.RESTMapper()
	cp, err := controlPlaneOf(ctx, r.Client, mapper, cluster)
	if err != nil || cp == nil || hasCISProfile(cp) {
		return true, err
	}
	var machines clusterv1.MachineList
	err = r.Client.List(ctx, &machines, client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if err != nil {
		return true, fmt.Errorf("listing the control-plane machines: %w", err)
	}
	mapping, err := mapper.RESTMapping(schema.GroupKind{Group: "bootstrap.cluster.x-k8s.io", Kind: "RKE2Config"})
	if err != nil {
		return true, fmt.Errorf("finding the bootstrap config's kind: %w", err)
	}
	configs := &unstructured.UnstructuredList{}
	configs.SetGroupVersionKind(mapping.GroupVersionKind.GroupVersion().WithKind("RKE2ConfigList"))
	if err = r.Client.List(ctx, configs, client.InNamespace(cluster.Namespace)); err != nil {
		return true, fmt.Errorf("listing the bootstrap configs: %w", err)
	}
	plain := map[string]bool{}
	for i := range configs.Items {
		plain[configs.Items[i].GetName()] = !hasCISProfile(&configs.Items[i])
	}
	return slices.ContainsFunc(machines.Items, func(m clusterv1.Machine) bool {
		return !plain[m.Spec.Bootstrap.ConfigRef.Name]
	}), nil
}

func hasCISProfile(o *unstructured.Unstructured) bool {
	profile, _, err := unstructured.NestedString(o.Object, "spec", "agentConfig", "cisProfile")
	return err != nil || profile != ""
}

func removeRKE2Profile(ctx context.Context, workload client.Client) error {
	var marked []*corev1.Namespace
	// kube-system comes first, for its DNS.
	for _, name := range []string{metav1.NamespaceSystem, metav1.NamespacePublic, metav1.NamespaceDefault} {
		if err := removeRKE2Policies(ctx, workload, name); err != nil {
			return err
		}
		ns := &corev1.Namespace{}
		if err := workload.Get(ctx, client.ObjectKey{Name: name}, ns); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("reading namespace %s: %w", name, err)
		}
		if markedByRKE2(ns) {
			marked = append(marked, ns)
		}
	}
	if len(marked) == 0 {
		return nil
	}
	if err := mountTokensAgain(ctx, workload); err != nil {
		return err
	}
	// The marks go last, so that a pass that failed above runs again.
	for _, ns := range marked {
		before := ns.DeepCopy()
		for a := range ns.Annotations {
			if fromRKE2Profile(a) {
				delete(ns.Annotations, a)
			}
		}
		if err := workload.Patch(ctx, ns, client.MergeFrom(before)); err != nil {
			return fmt.Errorf("unmarking namespace %s: %w", ns.Name, err)
		}
	}
	return nil
}

func removeRKE2Policies(ctx context.Context, workload client.Client, namespace string) error {
	policies := &networkingv1.NetworkPolicyList{}
	if err := workload.List(ctx, policies, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("listing the network policies of %s: %w", namespace, err)
	}
	// What restricts goes before what allows, so that no restriction is ever left alone.
	first := []string{flannelHostPolicy, coreDNSMetricsPolicy, "default-network-policy"}
	rank := func(p networkingv1.NetworkPolicy) int {
		if i := slices.Index(first, p.Name); i >= 0 {
			return i
		}
		return len(first)
	}
	slices.SortStableFunc(policies.Items, func(a, b networkingv1.NetworkPolicy) int { return cmp.Compare(rank(a), rank(b)) })
	for i := range policies.Items {
		p := &policies.Items[i]
		if !markedByRKE2(p) && p.Name != flannelHostPolicy && (namespace != metav1.NamespaceSystem || p.Name != coreDNSMetricsPolicy) {
			continue
		}
		if err := workload.Delete(ctx, p); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting network policy %s/%s: %w", namespace, p.Name, err)
		}
	}
	return nil
}

func mountTokensAgain(ctx context.Context, workload client.Client) error {
	unrestrict := client.RawPatch(types.MergePatchType, []byte(`{"automountServiceAccountToken":null}`))
	for _, name := range []string{metav1.NamespaceSystem, metav1.NamespacePublic, metav1.NamespaceDefault, corev1.NamespaceNodeLease} {
		account := &corev1.ServiceAccount{Namespace: name, Name: "default"}
		if err := workload.Patch(ctx, account, unrestrict); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("restoring the default ServiceAccount of %s: %w", name, err)
		}
	}
	return nil
}
