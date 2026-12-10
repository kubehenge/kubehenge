package provisioner

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// listCounter counts the lists made through it, and fails them when err is set.
type listCounter struct {
	client.Client

	lists atomic.Int32
	err   error
}

func (l *listCounter) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	l.lists.Add(1)
	if l.err != nil {
		return l.err
	}
	return l.Client.List(ctx, list, opts...)
}

func webCluster() *clusterv1.Cluster {
	return &clusterv1.Cluster{Namespace: "team-a", Name: "web"}
}

func TestVMWatchListsThatOnlyInformReadTheCache(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	live := &listCounter{Client: f.kube, err: errors.New("the API server was asked")}
	f.watch.Client, f.watch.Cache = live, f.kube
	vms, err := f.watch.clusterVMs(t.Context(), webCluster())
	if err != nil || len(vms) != 3 {
		t.Fatalf("VMs %d, error %v, want the 3 joined machines read from the cache", len(vms), err)
	}
	if n := live.lists.Load(); n != 0 {
		t.Errorf("%d live lists", n)
	}
}

func TestVMWatchReadsLiveWhatDecidesARelease(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	look := &vmLook{guests: map[int64]pveGuest{}}

	// Nothing is deleting in the cache: no live list is made.
	live := &listCounter{Client: f.kube}
	f.watch.Client, f.watch.Cache = live, f.kube
	if got, err := f.watch.deletingMachines(t.Context(), webCluster(), look); err != nil || len(got) != 0 || live.lists.Load() != 0 {
		t.Fatalf("deleting %v, error %v, %d live lists, want none of each", got, err, live.lists.Load())
	}

	// The cache still holds a machine deleting that is gone from the API server: what it decides on is read live.
	stale := newVMFixture(t)
	m := stale.machine("web-cp-0")
	m.Finalizers = []string{"test/hold"}
	if err := stale.kube.Update(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if err := stale.kube.Delete(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if stale.machine("web-cp-0").DeletionTimestamp.IsZero() {
		t.Fatal("the machine is not deleting")
	}
	live = &listCounter{Client: f.kube}
	f.watch.Client, f.watch.Cache = live, stale.kube
	got, err := f.watch.deletingMachines(t.Context(), webCluster(), look)
	if err != nil || len(got) != 0 {
		t.Errorf("deleting %v, error %v, want what the API server says: none", got, err)
	}
	if live.lists.Load() == 0 {
		t.Error("a machine deleting in the cache was not read live")
	}
}
