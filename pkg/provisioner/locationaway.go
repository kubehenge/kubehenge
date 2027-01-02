package provisioner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	HeldLocationUnreachable = "LocationUnreachable"

	locationAwayAfter  = 30 * time.Second
	locationReturned   = "kubehenge.dev/location-returned"
	locationSinceClock = "2006-01-02 15:04 MST"
)

var errLocationAway = errors.New("the deletion finishes once the location is back")

// LocationAway is why a cluster waits: its location is unreachable, or nothing of it has been read since its return.
func LocationAway(c *clusterv1.Cluster) string {
	cond := meta.FindStatusCondition(c.Status.Conditions, RemediationHeldCondition)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != HeldLocationUnreachable {
		return ""
	}
	return cond.Message
}

func Locations(ctx context.Context, r client.Reader, namespace string) ([]*Location, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(locationKind.GroupVersion().WithKind(locationKind.Kind + "List"))
	if err := r.List(ctx, list, client.InNamespace(namespace)); err != nil && !meta.IsNoMatchError(err) {
		return nil, fmt.Errorf("listing the locations: %w", err)
	}
	out := make([]*Location, 0, len(list.Items))
	for i := range list.Items {
		l, err := locationFrom(&list.Items[i])
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

func (l *Location) Name() string {
	if l.Spec.DisplayName != "" {
		return l.Spec.DisplayName
	}
	return l.ID
}

func (l *Location) UnreachableSince(now time.Time) (time.Time, bool) {
	return unreachableSince(l.Status.Conditions, now)
}

func unreachableSince(conditions []metav1.Condition, now time.Time) (time.Time, bool) {
	cond := meta.FindStatusCondition(conditions, LocationReachable)
	if cond == nil || cond.Status != metav1.ConditionFalse || now.Sub(cond.LastTransitionTime.Time) < locationAwayAfter {
		return time.Time{}, false
	}
	return cond.LastTransitionTime.Time, true
}

func (k *LocationKeeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *LocationKeeper) holdClusters(ctx context.Context, l *Location, since time.Time) error {
	clusters, err := k.clustersAt(ctx, l.ID)
	if err != nil {
		return err
	}
	why := fmt.Sprintf("location %s not reachable since %s", l.Name(), since.UTC().Format(locationSinceClock))
	var errs []error
	for _, c := range clusters {
		errs = append(errs, k.holdCluster(ctx, c, why))
	}
	return errors.Join(errs...)
}

func (k *LocationKeeper) holdCluster(ctx context.Context, c *clusterv1.Cluster, why string) error {
	machines, err := clusterMachines(ctx, k.Client, c)
	if err != nil {
		return err
	}
	holder := &VMWatch{Client: k.Client}
	errs := make([]error, 0, len(machines)+1)
	for i := range machines {
		errs = append(errs, holder.holdAway(ctx, &machines[i], why))
	}
	_, err = markCluster(ctx, k.Client, k.Reader, client.ObjectKeyFromObject(c), RemediationHeldCondition, &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: HeldLocationUnreachable,
		Message: why + ". Replacement, scaling, upgrades and image moves wait",
	})
	return errors.Join(append(errs, err)...)
}

// So that capmox looks at once and does not wait out its back-off.
func (k *LocationKeeper) touchReturned(ctx context.Context, id string) error {
	clusters, err := k.clustersAt(ctx, id)
	if err != nil {
		return err
	}
	patch := client.RawPatch("application/merge-patch+json",
		fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, locationReturned, k.now().UTC().Format(time.RFC3339)))
	var errs []error
	for _, c := range clusters {
		for _, kind := range []string{"ProxmoxClusterList", "ProxmoxMachineList"} {
			list := &unstructured.UnstructuredList{}
			list.SetGroupVersionKind(proxmoxMachineList().GroupVersionKind().GroupVersion().WithKind(kind))
			if err := k.Client.List(ctx, list, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
				errs = append(errs, fmt.Errorf("listing what capmox keeps of cluster %s/%s: %w", c.Namespace, c.Name, err))
				continue
			}
			for i := range list.Items {
				errs = append(errs, client.IgnoreNotFound(k.Client.Patch(ctx, &list.Items[i], patch)))
			}
		}
	}
	return errors.Join(errs...)
}

// A hold without a start: the host outage grace counts from the return.
func (w *VMWatch) holdAway(ctx context.Context, m *clusterv1.Machine, why string) error {
	held, ours := m.Annotations[HoldAnnotation]
	_, hasSince := m.Annotations[HoldSinceAnnotation]
	_, skipping := m.Annotations[clusterv1.MachineSkipRemediationAnnotation]
	if skipping && !ours || skipping && held == why && !hasSince {
		return nil
	}
	return w.patchHold(ctx, m, map[string]*string{
		clusterv1.MachineSkipRemediationAnnotation: new(""), HoldAnnotation: &why, HoldSinceAnnotation: nil, HoldUntilAnnotation: nil,
	})
}
