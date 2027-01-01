package provisioner

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const RollStalledCondition = "ControlPlaneRollStalled"

const (
	RollStalledAnswering   = "SuccessorNotReady"
	RollStalledUnreachable = "APIUnreachable"
)

const rollStallRest = " The cluster"

func RollStallHead(message string) string {
	head, _, _ := strings.Cut(message, rollStallRest)
	return head
}

const DefaultStallAfter = 20 * time.Minute

type RollWatch struct {
	Client         client.Client
	Reader         client.Reader
	Cache          client.Reader
	ClassNamespace string
	APIs           ClusterAPIs
	Events         events.EventRecorder
	Interval       time.Duration
	StallAfter     time.Duration
	Now            func() time.Time
}

func (*RollWatch) NeedLeaderElection() bool { return true }

func (w *RollWatch) Start(ctx context.Context) error {
	return every(ctx, w.Interval, func(ctx context.Context) {
		eachCluster(ctx, w.Client, w.ClassNamespace, "roll-watch", w.watch)
	})
}

func (w *RollWatch) watch(ctx context.Context, c *clusterv1.Cluster) error {
	cond, err := w.stalled(ctx, c)
	if err != nil {
		return err
	}
	if cond == nil && meta.FindStatusCondition(c.Status.Conditions, RollStalledCondition) == nil {
		return nil
	}
	before, err := markCluster(ctx, w.Client, w.Reader, client.ObjectKeyFromObject(c), RollStalledCondition, cond)
	if err != nil || w.Events == nil {
		return err
	}
	switch {
	case newlyMarked(before, cond):
		w.Events.Eventf(c, nil, corev1.EventTypeWarning, RollStalledCondition, "WatchRoll", "%s", shorten(cond.Message, watchEventMax))
	case before != nil && cond == nil:
		w.Events.Eventf(c, nil, corev1.EventTypeNormal, "ControlPlaneRollResumed", "WatchRoll", "the control plane's roll is no longer stalled")
	}
	return nil
}

const stallReasonMax = 400

type roll struct {
	successor, kept *clusterv1.Machine
	start           time.Time
}

func (w *RollWatch) stalled(ctx context.Context, c *clusterv1.Cluster) (*metav1.Condition, error) {
	r, ok, err := w.stalledRoll(ctx, c)
	if err != nil || !ok {
		return nil, err
	}
	waited := w.now().Sub(r.start)
	why := "Cluster API gives no reason"
	if ready := meta.FindStatusCondition(r.successor.Status.Conditions, clusterv1.MachineReadyCondition); ready != nil && ready.Message != "" {
		why = shorten(ready.Message, stallReasonMax)
	}
	command := fmt.Sprintf(`kubectl --namespace %s annotate cluster %s %s="{\"machine\":\"%s\",\"at\":\"$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)\"}"`,
		c.Namespace, c.Name, EtcdRestoreAnnotation, r.kept.Name)
	head := fmt.Sprintf("control-plane machine %s, which replaces %s, has not become ready in %s: %s.",
		r.successor.Name, r.kept.Name, waited.Truncate(time.Minute), why)
	actx, cancel := context.WithTimeout(ctx, watchReadTimeout)
	defer cancel()
	if w.APIs != nil && w.APIs.Ready(actx, c) != nil {
		return &metav1.Condition{
			Status: metav1.ConditionTrue, Reason: RollStalledUnreachable,
			Message: head + fmt.Sprintf(rollStallRest+" runs on the etcd members of both until it is, and its API does not answer, so one of them does not run. "+
				"Start what stopped if it can be. Otherwise reset etcd to %s's own and replace %s, with Recover on the cluster's page or: %s",
				r.kept.Name, r.successor.Name, command),
		}, nil
	}
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: RollStalledAnswering,
		Message: head + rollStallRest + "'s API still answers. Correct what holds the machine up, or replace it, with Recover on the cluster's page or: " +
			command,
	}, nil
}

func (w *RollWatch) stalledRoll(ctx context.Context, c *clusterv1.Cluster) (roll, bool, error) {
	if !c.DeletionTimestamp.IsZero() || ptr.Deref(c.Spec.Paused, false) || RestoreInProgress(c) {
		return roll{}, false, nil
	}
	if r := c.Spec.Topology.ControlPlane.Replicas; r == nil || *r != 1 {
		return roll{}, false, nil
	}
	var machines clusterv1.MachineList
	err := readOnly(w.Cache, w.Client).List(ctx, &machines, client.InNamespace(c.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if err != nil {
		return roll{}, false, fmt.Errorf("listing the control-plane machines: %w", err)
	}
	r, ok := rollPair(machines.Items)
	if !ok || machineReady(r.successor) {
		return roll{}, false, w.forgetRoll(ctx, c, machines.Items, r)
	}
	if r.start, err = w.rollStart(ctx, c, r); err != nil {
		return roll{}, false, err
	}
	if w.now().Sub(r.start) < cmp.Or(w.StallAfter, DefaultStallAfter) {
		return roll{}, false, nil
	}
	return r, true, nil
}

const RollSeenAnnotation = "kubehenge.dev/roll-seen"

func (w *RollWatch) rollStart(ctx context.Context, c *clusterv1.Cluster, r roll) (time.Time, error) {
	start := r.successor.CreationTimestamp.Time
	rolling, err := w.rollingOutSince(ctx, c)
	if err != nil {
		return start, err
	}
	if !rolling.IsZero() && rolling.Before(start) {
		start = rolling
	}
	if seen, malformed := time.Parse(time.RFC3339, r.kept.Annotations[RollSeenAnnotation]); malformed == nil {
		if seen.Before(start) {
			start = seen
		}
		return start, nil
	}
	if !rolling.IsZero() {
		return start, nil
	}
	before := r.kept.DeepCopy()
	metav1.SetMetaDataAnnotation(&r.kept.ObjectMeta, RollSeenAnnotation, w.now().UTC().Format(time.RFC3339))
	err = w.Client.Patch(ctx, r.kept, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	if err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
		return start, fmt.Errorf("recording when the roll that replaces %s began: %w", r.kept.Name, err)
	}
	return start, nil
}

func (w *RollWatch) forgetRoll(ctx context.Context, c *clusterv1.Cluster, machines []clusterv1.Machine, r roll) error {
	succeeded := r.successor != nil
	var marked []*clusterv1.Machine
	for i := range machines {
		if !machines[i].DeletionTimestamp.IsZero() && !succeeded {
			return nil
		}
		if _, ok := machines[i].Annotations[RollSeenAnnotation]; ok {
			marked = append(marked, &machines[i])
		}
	}
	if len(marked) == 0 {
		return nil
	}
	if !succeeded {
		cp, err := controlPlaneOf(ctx, w.Client, w.Client.RESTMapper(), c)
		if err != nil || cp == nil {
			return err
		}
		if upToDate, desired := replicasOf(cp); upToDate == nil || desired == nil || *upToDate < *desired {
			return nil
		}
	}
	for _, m := range marked {
		before := m.DeepCopy()
		delete(m.Annotations, RollSeenAnnotation)
		err := w.Client.Patch(ctx, m, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
		if err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			return fmt.Errorf("taking the roll mark off %s: %w", m.Name, err)
		}
	}
	return nil
}

func (w *RollWatch) rollingOutSince(ctx context.Context, c *clusterv1.Cluster) (time.Time, error) {
	cp, err := controlPlaneOf(ctx, w.Client, w.Client.RESTMapper(), c)
	if err != nil || cp == nil {
		return time.Time{}, err
	}
	conditions, _, _ := unstructured.NestedSlice(cp.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["type"] != clusterv1.RollingOutCondition || cond["status"] != string(metav1.ConditionTrue) {
			continue
		}
		at, isText := cond["lastTransitionTime"].(string)
		if since, err := time.Parse(time.RFC3339, at); isText && err == nil {
			return since, nil
		}
	}
	return time.Time{}, nil
}

func rollPair(machines []clusterv1.Machine) (roll, bool) {
	sorted := make([]*clusterv1.Machine, len(machines))
	for i := range machines {
		sorted[i] = &machines[i]
	}
	slices.SortFunc(sorted, func(a, b *clusterv1.Machine) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), cmp.Compare(a.Name, b.Name))
	})
	if len(sorted) == 0 || !sorted[len(sorted)-1].DeletionTimestamp.IsZero() {
		return roll{}, false
	}
	successor := sorted[len(sorted)-1]
	for _, m := range sorted[:len(sorted)-1] {
		if m.DeletionTimestamp.IsZero() {
			return roll{successor: successor, kept: m}, true
		}
	}
	return roll{}, false
}

func machineReady(m *clusterv1.Machine) bool {
	return meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition)
}

func (w *RollWatch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}
