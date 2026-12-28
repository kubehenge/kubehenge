package provisioner

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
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
	}
	workload := fake.NewClientBuilder().WithScheme(newRemoteScheme()).WithObjects(
		&corev1.Namespace{Name: metav1.NamespaceSystem, Annotations: map[string]string{"np.rke2.io/dns": "resolved"}},
		&corev1.Namespace{Name: metav1.NamespaceDefault, Annotations: mark},
		theirs, left[0], left[1], left[2], account(metav1.NamespaceDefault), account(corev1.NamespaceNodeLease),
	).Build()
	for range 2 {
		if err := removeRKE2Profile(t.Context(), workload); err != nil {
			t.Fatal(err)
		}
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
