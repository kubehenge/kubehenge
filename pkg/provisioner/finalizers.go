package provisioner

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// Cluster API adds its finalizer with an unlocked patch of the whole list, which drops one added just before it.
const clusterFinalizerWait = 2 * time.Second

func heldByClusterAPI(cluster *clusterv1.Cluster) bool {
	return controllerutil.ContainsFinalizer(cluster, clusterv1.ClusterFinalizer)
}

func removeClusterFinalizer(ctx context.Context, c client.Client, live client.Reader, cluster *clusterv1.Cluster, finalizer string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := &clusterv1.Cluster{}
		if err := liveOr(live, c).Get(ctx, client.ObjectKeyFromObject(cluster), fresh); err != nil {
			return fmt.Errorf("reading cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
		}
		if !controllerutil.ContainsFinalizer(fresh, finalizer) {
			fresh.DeepCopyInto(cluster)
			return nil
		}
		patch := client.MergeFromWithOptions(fresh.DeepCopy(), client.MergeFromWithOptimisticLock{})
		controllerutil.RemoveFinalizer(fresh, finalizer)
		if err := c.Patch(ctx, fresh, patch); err != nil {
			return fmt.Errorf("patching cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
		}
		fresh.DeepCopyInto(cluster)
		return nil
	})
	if apierrors.IsNotFound(err) {
		controllerutil.RemoveFinalizer(cluster, finalizer)
		return nil
	}
	return err //nolint:wrapcheck // wrapped inside
}
