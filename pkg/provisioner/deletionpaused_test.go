package provisioner

import (
	"slices"
	"strings"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// A paused cluster's deletion says that it is paused and how to resume it. It stays paused: clusterctl
// move pauses the clusters it deletes, and resuming one would destroy VMs that are still in use.
func TestDeletionOfAPausedClusterSaysSoAndStaysPaused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pause  func(*clusterv1.Cluster)
		resume string
	}{
		"spec": {
			func(c *clusterv1.Cluster) { c.Spec.Paused = new(true) },
			`kubectl --namespace team-a patch cluster web --type merge --patch '{"spec":{"paused":false}}'`,
		},
		"annotation": {
			func(c *clusterv1.Cluster) { c.Annotations = map[string]string{clusterv1.PausedAnnotation: ""} },
			"kubectl --namespace team-a annotate cluster web cluster.x-k8s.io/paused-",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDeletionFixture(t, &fakeCloud{}, tc.pause)
			f.reconcile()
			c := f.cluster()
			st := DeletionStatusOf(c)
			if len(st.Waiting) == 0 || !strings.HasPrefix(st.Waiting[0].Reason, PausedDeletion) || !strings.HasSuffix(st.Waiting[0].Reason, tc.resume) {
				t.Errorf("waiting %+v, want the pause first, ending in %s", st.Waiting, tc.resume)
			}
			if slices.ContainsFunc(st.Waiting, func(w DeletionWait) bool { return w.Kind == "Hook" }) {
				t.Errorf("waiting %+v, want no hook: Cluster API calls none of a paused cluster", st.Waiting)
			}
			if !slices.Contains(st.MayLeave, "Rancher registration") {
				t.Errorf("may leave %v, want the Rancher registration still", st.MayLeave)
			}
			if !paused(c) {
				t.Error("the controller resumed a deleted cluster")
			}
		})
	}
}
