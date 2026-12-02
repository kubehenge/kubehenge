package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// One request that keeps failing holds up no other, and is answered after a few tries.
func TestNamespaceRequestThatKeepsFailing(t *testing.T) {
	t.Parallel()
	asked := &corev1.ConfigMap{
		Namespace: "kubehenge-system", Name: ManagedNamespacesName,
		Data: map[string]string{NamespaceRequestPrefix + "stuck": "", NamespaceRequestPrefix + "fine": ""},
	}
	c := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(asked).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Namespace); ok && key.Name == "stuck" {
				return errors.New("namespace is terminating")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	n := &NamespaceRequests{Client: c, Reader: c, Namespace: "kubehenge-system"}
	read := func() map[string]string {
		cm := &corev1.ConfigMap{}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(asked), cm); err != nil {
			t.Fatal(err)
		}
		return cm.Data
	}
	for try := 1; try < namespaceTries; try++ {
		if err := n.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		data := read()
		if data["fine"] != NamespaceReady {
			t.Fatalf("try %d: fine = %q", try, data["fine"])
		}
		if _, waiting := data[NamespaceRequestPrefix+"stuck"]; !waiting || data["stuck"] != "" {
			t.Fatalf("try %d: stuck = %v", try, data)
		}
	}
	if err := n.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	data := read()
	if !strings.HasPrefix(data["stuck"], NamespaceErrorPrefix+"reading namespace stuck") {
		t.Fatalf("stuck = %q", data["stuck"])
	}
	if _, waiting := data[NamespaceRequestPrefix+"stuck"]; waiting {
		t.Fatal("request not taken")
	}
}

func TestNamespaceRequests(t *testing.T) {
	t.Parallel()
	asked := &corev1.ConfigMap{
		Namespace: "kubehenge-system", Name: ManagedNamespacesName,
		Data: map[string]string{
			NamespaceRequestPrefix + "team-a":           "",
			NamespaceRequestPrefix + "kube-system":      "",
			NamespaceRequestPrefix + "kubehenge-system": "",
			NamespaceRequestPrefix + "BAD":              "",
			NamespaceRequestPrefix + "prod":             "",
			NamespaceRequestPrefix + "made-before":      "",
		},
	}
	c := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(asked,
		&corev1.Namespace{Name: "prod"},
		&corev1.Namespace{Name: "made-before", Labels: map[string]string{InterfaceNamespaceLabel: trueText}},
	).Build()
	n := &NamespaceRequests{Client: c, Reader: c, Namespace: "kubehenge-system"}
	if err := n.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(asked), cm); err != nil {
		t.Fatal(err)
	}
	for key := range cm.Data {
		if strings.HasPrefix(key, NamespaceRequestPrefix) {
			t.Errorf("request %s was not taken", key)
		}
	}
	for _, ready := range []string{"team-a", "made-before"} {
		if cm.Data[ready] != NamespaceReady {
			t.Errorf("%s: answer %q", ready, cm.Data[ready])
		}
		ns := &corev1.Namespace{}
		if err := c.Get(t.Context(), client.ObjectKey{Name: ready}, ns); err != nil || ns.Labels[InterfaceNamespaceLabel] != trueText {
			t.Errorf("namespace %s: %v %v", ready, err, ns.Labels)
		}
		rb := &rbacv1.RoleBinding{}
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: ready, Name: InterfaceClusterRole}, rb); err != nil ||
			rb.RoleRef.Kind != "ClusterRole" || rb.RoleRef.Name != InterfaceClusterRole ||
			len(rb.Subjects) != 1 || rb.Subjects[0].Name != InterfaceName || rb.Subjects[0].Namespace != "kubehenge-system" {
			t.Errorf("role binding in %s: %v %+v", ready, err, rb)
		}
	}
	for namespace, why := range map[string]string{
		"kube-system": "holds Kubernetes'", "kubehenge-system": "holds Kubernetes'", "BAD": "is not a namespace name",
		"prod": "exists already and Kubehenge did not make it",
	} {
		if !strings.HasPrefix(cm.Data[namespace], NamespaceRefusedPrefix) || !strings.Contains(cm.Data[namespace], why) {
			t.Errorf("%s: answer %q", namespace, cm.Data[namespace])
		}
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: InterfaceClusterRole}, &rbacv1.RoleBinding{}); !apierrors.IsNotFound(err) {
			t.Errorf("role binding in %s: %v", namespace, err)
		}
	}
	for _, refused := range []string{"kubehenge-system", "BAD"} {
		if err := c.Get(t.Context(), client.ObjectKey{Name: refused}, &corev1.Namespace{}); !apierrors.IsNotFound(err) {
			t.Errorf("namespace %s: %v", refused, err)
		}
	}
}
