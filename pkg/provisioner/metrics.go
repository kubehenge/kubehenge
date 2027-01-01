package provisioner

import (
	"context"
	"time"

	prom "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const (
	hookLabel   = "hook"
	hookFastest = 0.005
	hookGrowth  = 4
	hookBuckets = 8
)

var (
	registry = promauto.With(metrics.Registry)

	hookWaits = registry.NewCounterVec(prom.CounterOpts{
		Name: "kubehenge_hook_waits_total",
		Help: "Answers of a Runtime Extension hook that had Cluster API wait and call it again.",
	}, []string{hookLabel})
	hookRefusals = registry.NewCounterVec(prom.CounterOpts{
		Name: "kubehenge_hook_refusals_total",
		Help: "Answers of a Runtime Extension hook that refused the request.",
	}, []string{hookLabel})
	hookDuration = registry.NewHistogramVec(prom.HistogramOpts{
		Name:    "kubehenge_hook_duration_seconds",
		Help:    "How long a Runtime Extension hook took to answer.",
		Buckets: prom.ExponentialBuckets(hookFastest, hookGrowth, hookBuckets),
	}, []string{hookLabel})

	rolloutsTotal = registry.NewCounterVec(prom.CounterOpts{
		Name: "kubehenge_machine_rollouts_total",
		Help: "Clusters whose machines settled, every one ready, or stalled on their way, by outcome.",
	}, []string{"outcome"})
	rolloutSeconds = registry.NewHistogram(prom.HistogramOpts{
		Name:    "kubehenge_machine_rollout_duration_seconds",
		Help:    "How long a cluster's machines took to settle, from when the controller first saw them on their way.",
		Buckets: []float64{60, 180, 300, 600, 900, 1200, 1800, 2700, 3600, 5400, 7200, 14400},
	})
)

func Measured[Req any, Resp runtimehooksv1.ResponseObject](name string, hook func(context.Context, Req, Resp)) func(context.Context, Req, Resp) {
	return func(ctx context.Context, req Req, resp Resp) {
		start := time.Now()
		hook(ctx, req, resp)
		hookDuration.WithLabelValues(name).Observe(time.Since(start).Seconds())
		if resp.GetStatus() == runtimehooksv1.ResponseStatusFailure {
			hookRefusals.WithLabelValues(name).Inc()
		}
		if retry, ok := any(resp).(runtimehooksv1.RetryResponseObject); ok && retry.GetRetryAfterSeconds() > 0 {
			hookWaits.WithLabelValues(name).Inc()
		}
	}
}
