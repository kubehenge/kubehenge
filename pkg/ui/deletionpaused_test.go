package ui

import (
	"context"
	"net/http"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestDeletingAPausedClusterResumesItOnceTheDeleteIsAccepted(t *testing.T) {
	t.Parallel()
	one := cluster("default", "one")
	one.Finalizers = []string{clusterv1.ClusterFinalizer}
	one.Annotations = map[string]string{clusterv1.PausedAnnotation: ""}
	one.Spec.Paused = new(true)
	h := newHarness(t, one)
	h.admitClusters()
	admitted, ok := h.server.currentKube().(client.WithWatch)
	if !ok {
		t.Fatal("the admitting client does not watch")
	}
	pausedAtDelete := false
	h.server.setKube(interceptor.NewClient(admitted, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			was := &clusterv1.Cluster{}
			if err := c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "one"}, was); err != nil {
				return err
			}
			pausedAtDelete = was.Spec.Paused != nil && *was.Spec.Paused
			return c.Delete(ctx, obj, opts...)
		},
	}))
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("DELETE", "/api/clusters/default/one", `{"confirm":"one"}`), http.StatusAccepted)
	got := storedCluster(t, h, "one")
	if !pausedAtDelete || got.DeletionTimestamp.IsZero() {
		t.Errorf("paused at the delete %t, deleting %t: want it deleted while still paused", pausedAtDelete, !got.DeletionTimestamp.IsZero())
	}
	if _, annotated := got.Annotations[clusterv1.PausedAnnotation]; annotated || (got.Spec.Paused != nil && *got.Spec.Paused) {
		t.Errorf("still paused: %v %v", got.Spec.Paused, got.Annotations)
	}
}
