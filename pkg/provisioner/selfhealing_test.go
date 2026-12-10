package provisioner

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func ownedClusters(t *testing.T, n int) *fake.ClientBuilder {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	b := fake.NewClientBuilder().WithScheme(scheme)
	for i := range n {
		c := &clusterv1.Cluster{Namespace: "kubehenge-system", Name: fmt.Sprintf("c%d", i)}
		c.Spec.Topology.ClassRef.Name = ClassPrefix + "kubeadm"
		b = b.WithObjects(c)
	}
	return b
}

func TestEachClusterLetsAHungClusterHoldUpNoOtherPastItsDeadline(t *testing.T) {
	t.Parallel()
	kube := ownedClusters(t, 6).Build()
	const deadline = 300 * time.Millisecond
	var mu sync.Mutex
	finished := map[string]time.Time{}
	var hungErr error
	start := time.Now()
	eachClusterBounded(t.Context(), kube, "kubehenge-system", "test", roundWorkers, deadline, func(ctx context.Context, c *clusterv1.Cluster) error {
		if c.Name == "c0" {
			<-ctx.Done()
			mu.Lock()
			hungErr = ctx.Err()
			finished[c.Name] = time.Now()
			mu.Unlock()
			return ctx.Err()
		}
		mu.Lock()
		finished[c.Name] = time.Now()
		mu.Unlock()
		return nil
	})
	if len(finished) != 6 {
		t.Fatalf("%d clusters looked at, want 6", len(finished))
	}
	if hungErr == nil {
		t.Error("the hung cluster's look was never cut short")
	}
	for name, at := range finished {
		if name != "c0" && !at.Before(finished["c0"]) {
			t.Errorf("%s finished after the hung cluster, so it waited on it", name)
		}
	}
	if took := time.Since(start); took > 10*deadline {
		t.Errorf("the round took %v, want about %v", took, deadline)
	}
}

func TestEachClusterRunsClustersAtOnceAndSeriallyOnRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(context.Context, func(context.Context, *clusterv1.Cluster) error)
		most int32
	}{
		{"pool", func(ctx context.Context, f func(context.Context, *clusterv1.Cluster) error) {
			eachCluster(ctx, ownedClusters(t, 12).Build(), "kubehenge-system", "test", f)
		}, roundWorkers},
		{"serial", func(ctx context.Context, f func(context.Context, *clusterv1.Cluster) error) {
			eachClusterSerially(ctx, ownedClusters(t, 12).Build(), "kubehenge-system", "test", f)
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var now, peak int32
			var seen atomic.Int32
			tc.run(t.Context(), func(context.Context, *clusterv1.Cluster) error {
				mu.Lock()
				now++
				peak = max(peak, now)
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				now--
				mu.Unlock()
				seen.Add(1)
				return nil
			})
			if seen.Load() != 12 || peak > tc.most || tc.most > 1 && peak < 2 {
				t.Errorf("%d looks, at most %d at once, want 12 and up to %d", seen.Load(), peak, tc.most)
			}
		})
	}
}

func TestHAReconcilesSeveralClustersAtOnceWithADeadline(t *testing.T) {
	t.Parallel()
	o := haControllerOptions()
	if o.MaxConcurrentReconciles != 4 || o.ReconciliationTimeout != 2*time.Minute {
		t.Errorf("options %+v, want 4 reconciles at once and a deadline of 2 minutes", o)
	}
}
