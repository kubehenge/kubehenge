package provisioner

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// removeClusterFinalizer takes one finalizer off a Cluster and leaves the others as stored. The
// caller's copy can be stale, and a patch built from it would put back a finalizer that Cluster API
// removed meanwhile, which the API server refuses on a cluster being deleted. The cluster is read
// past the cache, and the caller's copy is set to what was stored.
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
