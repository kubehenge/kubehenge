package provisioner

import (
	"context"
	"errors"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const capiFinalizer = "cluster.cluster.x-k8s.io"

func finalizerCluster(finalizers ...string) *clusterv1.Cluster {
	return &clusterv1.Cluster{Namespace: "team-a", Name: "web", Finalizers: finalizers}
}

func TestRemoveClusterFinalizerKeepsWhatIsStored(t *testing.T) {
	t.Parallel()
	stored := finalizerCluster(Finalizer)
	kube := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(stored).Build()
	stale := finalizerCluster(capiFinalizer, Finalizer)
	if err := removeClusterFinalizer(context.Background(), kube, kube, stale, Finalizer); err != nil {
		t.Fatal(err)
	}
	got := &clusterv1.Cluster{}
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(stored), got); err != nil {
		// A fake client drops an object that is deleted with no finalizer left.
		if client.IgnoreNotFound(err) != nil {
			t.Fatal(err)
		}
		return
	}
	if len(got.Finalizers) != 0 {
		t.Fatalf("finalizers = %v, want none", got.Finalizers)
	}
	if controllerutil.ContainsFinalizer(stale, Finalizer) || controllerutil.ContainsFinalizer(stale, capiFinalizer) {
		t.Fatalf("the caller's copy has %v, want what was stored", stale.Finalizers)
	}
}

func TestRemoveClusterFinalizerOfAGoneCluster(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	if err := removeClusterFinalizer(context.Background(), kube, kube, finalizerCluster(Finalizer), Finalizer); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveClusterFinalizerAlreadyOffWritesNothing(t *testing.T) {
	t.Parallel()
	kube := interceptor.NewClient(fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(finalizerCluster(capiFinalizer)).Build(),
		interceptor.Funcs{Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return errors.New("written")
		}})
	if err := removeClusterFinalizer(context.Background(), kube, kube, finalizerCluster(Finalizer), Finalizer); err != nil {
		t.Fatal(err)
	}
}
