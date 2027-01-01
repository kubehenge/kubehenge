package provisioner

import (
	"context"
	"sync"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	watchMessageMax  = 2048
	watchEventMax    = 1024
	watchReadTimeout = 15 * time.Second
	roundWorkers     = 4
	roundDeadline    = 30 * time.Second
)

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "..."
	cut := n - len(mark)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

func markCluster(ctx context.Context, c client.Client, live client.Reader, key client.ObjectKey, condType string, cond *metav1.Condition) (*metav1.Condition, error) {
	if cond != nil {
		set := *cond
		set.Type = condType
		set.Message = shorten(set.Message, watchMessageMax)
		cond = &set
	}
	return setClusterCondition(ctx, c, live, key, condType, cond)
}

func newlyMarked(before, now *metav1.Condition) bool {
	switch {
	case now == nil:
		return false
	case before == nil:
		return true
	default:
		return before.Status != now.Status || before.Reason != now.Reason
	}
}

func eachCluster(ctx context.Context, c client.Client, classNamespace, name string, look func(context.Context, *clusterv1.Cluster) error) {
	eachClusterBounded(ctx, c, classNamespace, name, roundWorkers, roundDeadline, look)
}

func readOnly(cache, live client.Reader) client.Reader { //nolint:ireturn // one of two readers given
	if cache != nil {
		return cache
	}
	return live
}

func eachClusterSerially(ctx context.Context, c client.Client, classNamespace, name string, look func(context.Context, *clusterv1.Cluster) error) {
	eachClusterBounded(ctx, c, classNamespace, name, 1, roundDeadline, look)
}

func eachClusterBounded(ctx context.Context, c client.Client, classNamespace, name string, workers int, deadline time.Duration, look func(context.Context, *clusterv1.Cluster) error) {
	log := ctrl.LoggerFrom(ctx).WithName(name)
	clusters := &clusterv1.ClusterList{}
	if err := c.List(ctx, clusters); err != nil {
		log.Error(err, "listing clusters")
		return
	}
	var owned []*clusterv1.Cluster
	for i := range clusters.Items {
		if Owns(&clusters.Items[i], classNamespace) {
			owned = append(owned, &clusters.Items[i])
		}
	}
	errs := make([]error, len(owned))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
start:
	for i, cluster := range owned {
		select {
		case <-ctx.Done():
			break start
		case sem <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-sem }()
			cctx, cancel := context.WithTimeout(ctx, deadline)
			defer cancel()
			errs[i] = look(cctx, cluster)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			logFailure(log, err, "watching a cluster", "cluster", owned[i].Namespace+"/"+owned[i].Name)
		}
	}
}

func every(ctx context.Context, interval time.Duration, do func(context.Context)) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		do(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
