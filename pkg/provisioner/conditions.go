package provisioner

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const KubehengeReadyCondition = "KubehengeReady"

const (
	ReconciledReason      = "Reconciled"
	ReconcileFailedReason = "ReconcileFailed"
)

const (
	// conditionMessageMax bounds a condition's message well below the API's limit of 32 KiB.
	conditionMessageMax = 4096
	// eventNoteMax is the events API's limit on an event's note, beyond which it refuses the event.
	eventNoteMax  = 1024
	reportTimeout = 30 * time.Second
)

func clip(s string, n int) string {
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

// After a conflict it reads through live, since the cache may not hold the write that conflicted.
func setClusterCondition(ctx context.Context, c client.Client, live client.Reader, key client.ObjectKey, condType string, cond *metav1.Condition) (*metav1.Condition, error) {
	var before *metav1.Condition
	var read client.Reader = c
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cluster := &clusterv1.Cluster{}
		if err := read.Get(ctx, key, cluster); err != nil {
			return fmt.Errorf("reading the cluster: %w", err)
		}
		read = liveOr(live, c)
		if found := meta.FindStatusCondition(cluster.Status.Conditions, condType); found != nil {
			before = found.DeepCopy()
		} else {
			before = nil
		}
		unchanged := cluster.DeepCopy()
		var changed bool
		if cond == nil {
			changed = meta.RemoveStatusCondition(&cluster.Status.Conditions, condType)
		} else {
			set := *cond
			set.ObservedGeneration = cluster.Generation
			changed = meta.SetStatusCondition(&cluster.Status.Conditions, set)
		}
		if !changed {
			return nil
		}
		return c.Status().Patch(ctx, cluster, client.MergeFromWithOptions(unchanged, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		return before, fmt.Errorf("setting the cluster's %s condition: %w", condType, err)
	}
	return before, nil
}

func keepCondition(ctx context.Context, c client.Client, live client.Reader, cluster *clusterv1.Cluster, condType string, cond *metav1.Condition) (bool, error) {
	found := meta.FindStatusCondition(cluster.Status.Conditions, condType)
	switch {
	case cond == nil && found == nil:
		return false, nil
	case cond != nil && found != nil && found.Status == cond.Status && found.Reason == cond.Reason && found.Message == shorten(cond.Message, watchMessageMax):
		return false, nil
	}
	_, err := markCluster(ctx, c, live, client.ObjectKeyFromObject(cluster), condType, cond)
	return true, err
}

func liveOr(live client.Reader, c client.Client) client.Reader { //nolint:ireturn // either reader serves
	if live == nil {
		return c
	}
	return live
}

func (r *Reconciler) report(ctx context.Context, cluster *clusterv1.Cluster, reconcileErr error) {
	if apierrors.IsConflict(reconcileErr) || reconcileErr == nil && !cluster.DeletionTimestamp.IsZero() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportTimeout)
	defer cancel()
	cond := metav1.Condition{Type: KubehengeReadyCondition, Status: metav1.ConditionTrue, Reason: ReconciledReason}
	if reconcileErr != nil {
		message := reconcileErr.Error()
		if down, ok := apiDown(cluster, reconcileErr); ok {
			message = down
		}
		reason := failureReason(reconcileErr)
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, reason, clip(message, conditionMessageMax)
		if r.Events != nil {
			r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, reason, "Reconcile", "%s", clip(message, eventNoteMax))
		}
	}
	if _, err := setClusterCondition(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), KubehengeReadyCondition, &cond); err != nil && !apierrors.IsNotFound(err) {
		ctrl.LoggerFrom(ctx).Error(err, "recording the outcome of the reconcile")
	}
}
