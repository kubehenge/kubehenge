package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/annotations"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	SiteRollAnnotation                  = "kubehenge.dev/site-ca-roll"
	SiteRollCondition                   = "SiteCARoll"
	UpgradeWindowInvalidReason          = "UpgradeWindowInvalid"
	SiteCANotGivenReason                = "SiteCANotGiven"
	SiteCARollSlowReason                = "SiteCARollSlow"
	SiteTimeZoneCondition               = "SiteTimeZone"
	SiteTimeZoneInvalidReason           = "TimeZoneInvalid"
	SiteCACondition                     = "SiteCA"
	SiteCAInvalidReason                 = "AuthorityInvalid"
	ReleaseMirrorCondition              = "ReleaseMirror"
	ReleaseMirrorAuthorityInvalidReason = "AuthorityInvalid"

	siteRollSettle = 15 * time.Minute

	siteRollSlow = time.Hour

	controlPlaneKey = "ControlPlane"
)

type siteRollNote struct {
	At          time.Time        `json:"at"`
	Generations map[string]int64 `json:"generations"`
	Settled     *time.Time       `json:"settled,omitempty"`
}

type rolloutObject struct {
	Observed          int64
	UpToDate, Desired *int32
}

func (n siteRollNote) pending(now time.Time, current map[string]rolloutObject) bool {
	waiting := now.Sub(n.At) < siteRollSettle
	for name, was := range n.Generations {
		o, ok := current[name]
		if !ok {
			continue
		}
		if waiting && o.Observed <= was {
			return true
		}
		if o.UpToDate != nil && o.Desired != nil && *o.UpToDate < *o.Desired {
			return true
		}
	}
	return false
}

func controlPlaneOf(ctx context.Context, rd client.Reader, mapper meta.RESTMapper, c *clusterv1.Cluster) (*unstructured.Unstructured, error) {
	ref := c.Spec.ControlPlaneRef
	if ref.Name == "" {
		return nil, nil //nolint:nilnil // no control plane object to read
	}
	mapping, err := mapper.RESTMapping(schema.GroupKind{Group: ref.APIGroup, Kind: ref.Kind})
	if err != nil {
		return nil, fmt.Errorf("finding the control plane's kind: %w", err)
	}
	cp := &unstructured.Unstructured{}
	cp.SetGroupVersionKind(mapping.GroupVersionKind)
	if err = rd.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: ref.Name}, cp); err != nil {
		return nil, client.IgnoreNotFound(err) //nolint:wrapcheck // the caller names the cluster
	}
	return cp, nil
}

func replicasOf(cp *unstructured.Unstructured) (*int32, *int32) {
	read := func(path ...string) *int32 {
		v, found, err := unstructured.NestedInt64(cp.Object, path...)
		if err != nil || !found {
			return nil
		}
		n := int32(v) //nolint:gosec // a replica count
		return &n
	}
	upToDate := read("status", "upToDateReplicas")
	if upToDate == nil {
		upToDate = read("status", "updatedReplicas")
	}
	return upToDate, read("spec", "replicas")
}

func rolloutObjects(ctx context.Context, rd client.Reader, mapper meta.RESTMapper, c *clusterv1.Cluster) (map[string]int64, map[string]rolloutObject, error) {
	generations, current := map[string]int64{}, map[string]rolloutObject{}
	cp, err := controlPlaneOf(ctx, rd, mapper, c)
	if err != nil {
		return nil, nil, err
	}
	if cp != nil {
		observed, _, _ := unstructured.NestedInt64(cp.Object, "status", "observedGeneration")
		o := rolloutObject{Observed: observed}
		o.UpToDate, o.Desired = replicasOf(cp)
		generations[controlPlaneKey], current[controlPlaneKey] = cp.GetGeneration(), o
	}
	var deployments clusterv1.MachineDeploymentList
	if err = rd.List(ctx, &deployments, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil, nil, fmt.Errorf("listing the MachineDeployments: %w", err)
	}
	for i := range deployments.Items {
		md := &deployments.Items[i]
		name := "MachineDeployment/" + md.Name
		generations[name] = md.Generation
		current[name] = rolloutObject{Observed: md.Status.ObservedGeneration, UpToDate: md.Status.UpToDateReplicas, Desired: md.Spec.Replicas}
	}
	return generations, current, nil
}

func (r *Reconciler) siteRollNote(ctx context.Context, c *clusterv1.Cluster) (string, error) {
	generations, _, err := rolloutObjects(ctx, r.Reader, r.Client.RESTMapper(), c)
	if err != nil {
		return "", fmt.Errorf("reading the rollout of %s/%s: %w", c.Namespace, c.Name, err)
	}
	raw, err := json.Marshal(siteRollNote{At: r.now().UTC(), Generations: generations})
	if err != nil {
		return "", fmt.Errorf("encoding the rollout note: %w", err)
	}
	return string(raw), nil
}

func SiteRollSettling(ctx context.Context, kube client.Client, clusters []clusterv1.Cluster, now time.Time) map[client.ObjectKey]bool {
	settling := map[client.ObjectKey]bool{}
	for i := range clusters {
		c := &clusters[i]
		raw, ok := c.Annotations[SiteRollAnnotation]
		if !ok {
			continue
		}
		var note siteRollNote
		if json.Unmarshal([]byte(raw), &note) != nil || note.At.After(now) || note.Settled != nil {
			continue
		}
		unavailable := !annotations.IsPaused(c, c) && !meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterAvailableCondition)
		_, current, err := rolloutObjects(ctx, kube, kube.RESTMapper(), c)
		if err != nil {
			settling[client.ObjectKeyFromObject(c)] = now.Sub(note.At) < siteRollSettle || unavailable
			continue
		}
		settling[client.ObjectKeyFromObject(c)] = note.pending(now, current) || unavailable
	}
	return settling
}

func SiteRollSlow(clusters []clusterv1.Cluster, settling map[client.ObjectKey]bool, now time.Time) []client.ObjectKey {
	var slow []client.ObjectKey
	for i := range clusters {
		c := &clusters[i]
		key := client.ObjectKeyFromObject(c)
		if !settling[key] || annotations.IsPaused(c, c) || !c.DeletionTimestamp.IsZero() {
			continue
		}
		var note siteRollNote
		if json.Unmarshal([]byte(c.Annotations[SiteRollAnnotation]), &note) == nil && now.Sub(note.At) > siteRollSlow {
			slow = append(slow, key)
		}
	}
	return slow
}

func (r *Reconciler) settleSiteRoll(ctx context.Context, key client.ObjectKey) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var live clusterv1.Cluster
		if err := r.Reader.Get(ctx, key, &live); err != nil {
			return client.IgnoreNotFound(err)
		}
		var note siteRollNote
		raw, ok := live.Annotations[SiteRollAnnotation]
		ok = ok && json.Unmarshal([]byte(raw), &note) == nil
		now := r.now()
		if !ok || note.Settled != nil || note.At.After(now) ||
			!meta.IsStatusConditionTrue(live.Status.Conditions, clusterv1.ClusterAvailableCondition) ||
			SiteRollSettling(ctx, r.Client, []clusterv1.Cluster{live}, now)[key] {
			return nil
		}
		settled := now.UTC()
		note.Settled = &settled
		marked, err := json.Marshal(note)
		if err != nil {
			return fmt.Errorf("encoding the rollout note: %w", err)
		}
		before := live.DeepCopy()
		live.Annotations[SiteRollAnnotation] = string(marked)
		return r.Client.Patch(ctx, &live, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		return fmt.Errorf("marking the site CA roll of %s settled: %w", key, err)
	}
	return nil
}

func (r *Reconciler) reportSiteRollSlow(ctx context.Context, c *clusterv1.Cluster) error {
	cond := metav1.Condition{
		Type: SiteRollCondition, Status: metav1.ConditionFalse, Reason: SiteCARollSlowReason,
		Message: "The node replacement has run for over an hour. It ends once the nodes are replaced and the cluster is Available.",
	}
	if _, err := setClusterCondition(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(c), SiteRollCondition, &cond); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *Reconciler) reportSiteRollBlocked(ctx context.Context, c *clusterv1.Cluster, why error) error {
	return r.reportSiteIssue(ctx, c, SiteRollCondition, UpgradeWindowInvalidReason, why.Error())
}

func (r *Reconciler) clearSiteRollBlocked(ctx context.Context, c *clusterv1.Cluster) error {
	return r.clearSiteIssue(ctx, c, SiteRollCondition)
}

func (r *Reconciler) reportSiteIssue(ctx context.Context, c *clusterv1.Cluster, condType, reason, message string) error {
	message = clip(message, conditionMessageMax)
	if r.Events != nil {
		r.Events.Eventf(c, nil, corev1.EventTypeWarning, reason, "RollSiteCA", "%s", clip(message, eventNoteMax))
	}
	cond := metav1.Condition{Type: condType, Status: metav1.ConditionFalse, Reason: reason, Message: message}
	if _, err := setClusterCondition(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(c), condType, &cond); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *Reconciler) clearSiteIssue(ctx context.Context, c *clusterv1.Cluster, condType string) error {
	if meta.FindStatusCondition(c.Status.Conditions, condType) == nil {
		return nil
	}
	if _, err := setClusterCondition(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(c), condType, nil); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
