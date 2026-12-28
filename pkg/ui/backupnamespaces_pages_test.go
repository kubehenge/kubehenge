package ui

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestNamespacesInUsePastTheFirstPage(t *testing.T) {
	t.Parallel()
	kube := kubefake.NewClientset()
	kube.PrependReactor("list", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		list, ok := action.(k8stesting.ListActionImpl)
		if !ok {
			t.Fatalf("list action %T", action)
		}
		ns, more := "first", "next"
		if list.ListOptions.Continue != "" {
			ns, more = "later", ""
		}
		meta := metav1.ListMeta{Continue: more}
		if action.GetResource().Resource == "pods" {
			return true, &corev1.PodList{ListMeta: meta, Items: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Namespace: ns + "-pod"}}}}, nil
		}
		return true, &corev1.PersistentVolumeClaimList{ListMeta: meta, Items: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Namespace: ns + "-claim"}}}}, nil
	})
	got := namespacesInUse(t.Context(), &Workload{Kube: kube}, backupAt("b", "default", "Completed", "2026-10-09T02:00:00Z"))
	if want := []string{"first-claim", "first-pod", "later-claim", "later-pod"}; !slices.Equal(got, want) {
		t.Errorf("namespaces %v, want %v", got, want)
	}
}
