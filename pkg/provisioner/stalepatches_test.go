package provisioner

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// racing wraps kube so that the first patch of a Cluster whose body holds marker is preceded by
// race, a write from another writer.
func racing(t *testing.T, kube client.Client, marker string, race func(c client.Client)) client.Client {
	t.Helper()
	w, ok := kube.(client.WithWatch)
	if !ok {
		t.Fatal("the client does not watch")
	}
	var fired atomic.Bool
	return interceptor.NewClient(w, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, isCluster := obj.(*clusterv1.Cluster); isCluster {
				if data, err := patch.Data(obj); err == nil && strings.Contains(string(data), marker) && fired.CompareAndSwap(false, true) {
					race(c)
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
}

func TestFinalizerPatchesKeepAFinalizerAnotherWriterAdded(t *testing.T) {
	t.Parallel()
	const other = "kubehenge.dev/other"
	for name, c := range map[string]struct {
		held []string
		// retried: the change reads the cluster again on a conflict, so it ends without one.
		retried bool
		run     func(kube client.Client, cluster *clusterv1.Cluster) error
	}{
		"proxmox add": {nil, false, func(kube client.Client, cl *clusterv1.Cluster) error {
			return (&Reconciler{Client: kube}).addFinalizer(context.Background(), cl)
		}},
		"autoscaler add": {nil, false, func(kube client.Client, cl *clusterv1.Cluster) error {
			return (&AutoscalerReconciler{Client: kube}).hold(context.Background(), cl)
		}},
		"autoscaler release": {[]string{AutoscalerFinalizer}, true, func(kube client.Client, cl *clusterv1.Cluster) error {
			return (&AutoscalerReconciler{Client: kube}).release(context.Background(), cl)
		}},
		"snapshots add": {nil, false, func(kube client.Client, cl *clusterv1.Cluster) error {
			return (&EtcdSnapshotter{Client: kube}).holdDeletion(context.Background(), cl)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scheme := runtime.NewScheme()
			if err := clusterv1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			cluster := &clusterv1.Cluster{Namespace: "clusters", Name: "web", Finalizers: c.held}
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster).Build()
			read := &clusterv1.Cluster{}
			if err := kube.Get(context.Background(), client.ObjectKeyFromObject(cluster), read); err != nil {
				t.Fatal(err)
			}
			racy := racing(t, kube, "finalizers", func(c client.Client) {
				fresh := &clusterv1.Cluster{}
				if err := c.Get(context.Background(), client.ObjectKeyFromObject(cluster), fresh); err != nil {
					t.Error(err)
				}
				fresh.Finalizers = append(fresh.Finalizers, other)
				if err := c.Update(context.Background(), fresh); err != nil {
					t.Error(err)
				}
			})
			if err := c.run(racy, read); (c.retried && err != nil) || (!c.retried && !apierrors.IsConflict(err)) {
				t.Errorf("error %v, want a conflict unless the change retries", err)
			}
			got := &clusterv1.Cluster{}
			if err := kube.Get(context.Background(), client.ObjectKeyFromObject(cluster), got); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(got.Finalizers, other) {
				t.Errorf("finalizers %v lost %s", got.Finalizers, other)
			}
		})
	}
}

func TestEtcdSnapshotterKeepsARequestMadeDuringARun(t *testing.T) {
	t.Parallel()
	f := newEtcdFixture(t, withRequest(etcdCluster(`{"enabled":true,"target":"store"}`)))
	s := f.snapshotter(&fakeEtcd{data: etcdData(10 << 10)}, etcdNow)
	const newer = `{"by":"admin@pve","at":"2026-10-21T12:30:00Z"}`
	s.Client = racing(t, f.kube, `"`+EtcdSnapshotAnnotation+`":`, func(c client.Client) {
		fresh := &clusterv1.Cluster{}
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(f.cluster()), fresh); err != nil {
			t.Error(err)
		}
		fresh.Annotations[EtcdSnapshotRequestAnnotation] = newer
		if err := c.Update(context.Background(), fresh); err != nil {
			t.Error(err)
		}
	})
	reconcileEtcd(t, s)
	got := f.cluster()
	if got.Annotations[EtcdSnapshotRequestAnnotation] != newer {
		t.Errorf("request %q, want the newer one kept", got.Annotations[EtcdSnapshotRequestAnnotation])
	}
	if got.Annotations[EtcdSnapshotAnnotation] == "" {
		t.Error("the snapshot was not recorded")
	}
}

func TestEtcdSnapshotterTakesTheAnsweredRequestAway(t *testing.T) {
	t.Parallel()
	f := newEtcdFixture(t, withRequest(etcdCluster(`{"enabled":true,"target":"store"}`)))
	reconcileEtcd(t, f.snapshotter(&fakeEtcd{data: etcdData(10 << 10)}, etcdNow))
	if v, ok := f.cluster().Annotations[EtcdSnapshotRequestAnnotation]; ok {
		t.Errorf("the answered request %q stays", v)
	}
}

func TestEtcdMaintainerKeepsADefragRequestMadeDuringARun(t *testing.T) {
	t.Parallel()
	r := newMaintenanceRig(t, nil, fragmented("a", true))
	askForDefrag(t, r)
	const newer = `{"by":"admin@pve"}`
	r.m.Client = racing(t, r.kube, EtcdStatusAnnotation, func(c client.Client) {
		fresh := &clusterv1.Cluster{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: "web"}, fresh); err != nil {
			t.Error(err)
		}
		fresh.Annotations[EtcdDefragRequestAnnotation] = newer
		if err := c.Update(context.Background(), fresh); err != nil {
			t.Error(err)
		}
	})
	got, _ := r.reconcile(t)
	if got.Annotations[EtcdDefragRequestAnnotation] != newer {
		t.Errorf("request %q, want the newer one kept", got.Annotations[EtcdDefragRequestAnnotation])
	}
	if got.Annotations[EtcdStatusAnnotation] == "" {
		t.Error("the status was not recorded")
	}
}

func TestEtcdMaintainerTakesTheAnsweredRequestAway(t *testing.T) {
	t.Parallel()
	r := newMaintenanceRig(t, nil, fragmented("a", true))
	askForDefrag(t, r)
	got, _ := r.reconcile(t)
	if v, ok := got.Annotations[EtcdDefragRequestAnnotation]; ok {
		t.Errorf("the answered request %q stays", v)
	}
}
