package provisioner

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestRemoveRKE2Profile(t *testing.T) {
	t.Parallel()
	mark := map[string]string{"np.rke2.io": "resolved"}
	policy := func(namespace, name string, annotations map[string]string) *networkingv1.NetworkPolicy {
		return &networkingv1.NetworkPolicy{Namespace: namespace, Name: name, Annotations: annotations}
	}
	account := func(namespace string) *corev1.ServiceAccount {
		return &corev1.ServiceAccount{
			Namespace: namespace, Name: "default",
			AutomountServiceAccountToken: new(false),
		}
	}
	theirs := policy(metav1.NamespaceDefault, "theirs", nil)
	left := []*networkingv1.NetworkPolicy{
		policy(metav1.NamespaceSystem, coreDNSMetricsPolicy, nil),
		policy(metav1.NamespaceSystem, "default-network-dns-policy", map[string]string{"np.rke2.io/dns": "resolved"}),
		policy(metav1.NamespaceDefault, "default-network-policy", mark),
		policy(metav1.NamespaceSystem, flannelHostPolicy, nil),
		policy(metav1.NamespacePublic, flannelHostPolicy, nil),
		policy(metav1.NamespaceDefault, flannelHostPolicy, nil),
	}
	var deleted []string
	workload := fake.NewClientBuilder().WithScheme(newRemoteScheme()).WithObjects(
		&corev1.Namespace{Name: metav1.NamespaceSystem, Annotations: map[string]string{"np.rke2.io/dns": "resolved"}},
		&corev1.Namespace{Name: metav1.NamespaceDefault, Annotations: mark},
		theirs, account(metav1.NamespaceDefault), account(corev1.NamespaceNodeLease),
	).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
			deleted = append(deleted, o.GetNamespace()+"/"+o.GetName())
			return c.Delete(ctx, o, opts...)
		},
	}).Build()
	for _, p := range left {
		if err := workload.Create(t.Context(), p.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := removeRKE2Profile(t.Context(), workload); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"kube-system/" + flannelHostPolicy, "kube-system/" + coreDNSMetricsPolicy, "kube-system/default-network-dns-policy",
		"kube-public/" + flannelHostPolicy, "default/" + flannelHostPolicy, "default/default-network-policy",
	}
	if !slices.Equal(deleted, want) {
		t.Errorf("deleted %v, want %v", deleted, want)
	}
	for _, p := range left {
		if err := workload.Get(t.Context(), client.ObjectKeyFromObject(p), &networkingv1.NetworkPolicy{}); !apierrors.IsNotFound(err) {
			t.Errorf("%s is left: %v", p.Name, err)
		}
	}
	if err := workload.Get(t.Context(), client.ObjectKeyFromObject(theirs), &networkingv1.NetworkPolicy{}); err != nil {
		t.Errorf("a user's own policy: %v", err)
	}
	for _, namespace := range []string{metav1.NamespaceDefault, corev1.NamespaceNodeLease} {
		got := &corev1.ServiceAccount{}
		if err := workload.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "default"}, got); err != nil {
			t.Fatal(err)
		}
		if got.AutomountServiceAccountToken != nil {
			t.Errorf("%s: the default account still mounts no token", namespace)
		}
	}
	got := &corev1.Namespace{}
	if err := workload.Get(t.Context(), client.ObjectKey{Name: metav1.NamespaceSystem}, got); err != nil {
		t.Fatal(err)
	}
	if markedByRKE2(got) {
		t.Errorf("kube-system is still marked: %v", got.Annotations)
	}
}

func TestRemoveCISLeftoversWaitsForTheControlPlane(t *testing.T) {
	t.Parallel()
	controlGVK := schema.GroupVersionKind{Group: "controlplane.cluster.x-k8s.io", Version: "v1beta2", Kind: "RKE2ControlPlane"}
	configGVK := schema.GroupVersionKind{Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta2", Kind: "RKE2Config"}
	object := func(gvk schema.GroupVersionKind, name, profile string) *unstructured.Unstructured {
		o := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"agentConfig": map[string]any{}}}}
		o.SetGroupVersionKind(gvk)
		o.SetNamespace("team-a")
		o.SetName(name)
		if profile != "" {
			if err := unstructured.SetNestedField(o.Object, profile, "spec", "agentConfig", "cisProfile"); err != nil {
				t.Fatal(err)
			}
		}
		return o
	}
	c := cluster()
	c.Spec.Topology.ClassRef.Name = "kubehenge-rke2"
	c.Spec.ControlPlaneRef = clusterv1.ContractVersionedObjectReference{APIGroup: controlGVK.Group, Kind: controlGVK.Kind, Name: "web"}
	c.Status.Conditions = []metav1.Condition{{Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue}}
	machine := func(name string) *clusterv1.Machine {
		return &clusterv1.Machine{
			Namespace: "team-a", Name: name, Labels: map[string]string{
				clusterv1.ClusterNameLabel: c.Name, clusterv1.MachineControlPlaneLabel: "",
			},
			Spec: clusterv1.MachineSpec{Bootstrap: clusterv1.Bootstrap{ConfigRef: clusterv1.ContractVersionedObjectReference{Name: name}}},
		}
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{controlGVK.GroupVersion(), configGVK.GroupVersion()})
	mapper.Add(controlGVK, meta.RESTScopeNamespace)
	mapper.Add(configGVK, meta.RESTScopeNamespace)
	for name, test := range map[string]struct {
		control string
		configs []string
		removed bool
	}{
		"one machine's config is hardened":         {"", []string{"", "cis"}, false},
		"one machine's config is missing":          {"", []string{""}, false},
		"the control plane object has the profile": {"cis", []string{"", ""}, false},
		"none has the profile":                     {"", []string{"", ""}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scheme := runtime.NewScheme()
			if err := clusterv1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			objects := []client.Object{object(controlGVK, "web", test.control), machine("a"), machine("b")}
			for i, profile := range test.configs {
				objects = append(objects, object(configGVK, []string{"a", "b"}[i], profile))
			}
			policy := &networkingv1.NetworkPolicy{Namespace: metav1.NamespaceSystem, Name: flannelHostPolicy}
			workload := fake.NewClientBuilder().WithScheme(newRemoteScheme()).WithObjects(policy.DeepCopy()).Build()
			r := &Reconciler{
				Client:  fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(objects...).Build(),
				Remotes: &Remotes{byCluster: map[string]remote{remoteKey(c): {client: workload, until: time.Now().Add(time.Hour)}}},
			}
			if err := r.removeCISLeftovers(t.Context(), c, &Addons{}); err != nil {
				t.Fatal(err)
			}
			err := workload.Get(t.Context(), client.ObjectKeyFromObject(policy), &networkingv1.NetworkPolicy{})
			if apierrors.IsNotFound(err) != test.removed {
				t.Errorf("removed %v, want %v: %v", apierrors.IsNotFound(err), test.removed, err)
			}
		})
	}
}
