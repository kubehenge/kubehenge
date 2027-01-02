package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	silenceCreator       = "kubehenge"
	silenceCommentPrefix = "Set by "
	changeSilenceFor     = 30 * time.Minute
	silenceRenewal       = time.Minute
	silenceBackoffFirst  = 15 * time.Second
	silenceBackoffMost   = 5 * time.Minute
)

type SilenceReconciler struct {
	Client         client.Client
	ClassNamespace string
	Alertmanagers  func(ctx context.Context, c *clusterv1.Cluster) (AlertmanagerAPI, bool, error)
	Now            func() time.Time

	mu       sync.Mutex
	failures map[types.NamespacedName]int
}

func (r *SilenceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	toCluster := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		name := o.GetLabels()[clusterv1.ClusterNameLabel]
		if name == "" {
			return nil
		}
		return []ctrl.Request{{Namespace: o.GetNamespace(), Name: name}}
	})
	machineChanged := predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		old, ok1 := e.ObjectOld.(*clusterv1.Machine)
		now, ok2 := e.ObjectNew.(*clusterv1.Machine)
		return !ok1 || !ok2 || old.Annotations[SilenceAnnotation] != now.Annotations[SilenceAnnotation] ||
			old.DeletionTimestamp.IsZero() != now.DeletionTimestamp.IsZero() ||
			old.Status.NodeRef.Name != now.Status.NodeRef.Name || old.Status.Phase != now.Status.Phase
	}}
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		Watches(&clusterv1.Machine{}, toCluster, builder.WithPredicates(machineChanged)).
		Named("silences").
		Complete(r)
	if err != nil {
		return fmt.Errorf("setting up the silence reconciler: %w", err)
	}
	return nil
}

func (r *SilenceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := r.reconcileOnce(ctx, req)
	if err == nil {
		r.mu.Lock()
		delete(r.failures, req.NamespacedName)
		r.mu.Unlock()
		return result, nil
	}
	r.mu.Lock()
	if r.failures == nil {
		r.failures = map[types.NamespacedName]int{}
	}
	r.failures[req.NamespacedName]++
	wait := min(silenceBackoffFirst<<(r.failures[req.NamespacedName]-1), silenceBackoffMost)
	r.mu.Unlock()
	ctrl.LoggerFrom(ctx).V(1).Info("Alertmanager's silences are not set yet, looking again", "after", wait.String(), "reason", err.Error())
	return ctrl.Result{RequeueAfter: wait}, nil
}

func (r *SilenceReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

type silenceSubject struct {
	name     string
	object   client.Object
	silence  Silence
	matchers []silenceMatcher
}

func (s *silenceSubject) comment() string {
	by := SilenceAnnotation
	if s.silence.Auto {
		by = AutoSilenceAnnotation
	}
	return silenceCommentPrefix + by + " on " + s.name
}

func subjectOfComment(comment string) (string, bool) {
	rest, ok := strings.CutPrefix(comment, silenceCommentPrefix)
	if !ok {
		return "", false
	}
	_, subject, ok := strings.Cut(rest, " on ")
	return subject, ok
}

func (r *SilenceReconciler) reconcileOnce(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := r.Client.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading cluster %s: %w", req.NamespacedName, err)
	}
	if !ownedAndLive(cluster, r.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	var list clusterv1.MachineList
	if err := r.Client.List(ctx, &list, client.InNamespace(cluster.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing the machines of cluster %s: %w", req.NamespacedName, err)
	}
	now := r.now()
	changing := ChangeRunning(list.Items, now)
	subjects := silenceSubjects(cluster, list.Items, now)
	monitored, err := monitors(nil, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	var kept map[string]string
	if monitored {
		am, found, err := r.Alertmanagers(ctx, cluster)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !found {
			return ctrl.Result{RequeueAfter: waitInterval}, nil
		}
		if kept, err = r.keepSilences(ctx, am, subjects, now); err != nil {
			return ctrl.Result{}, err
		}
	} else {
		kept = map[string]string{}
		for i := range subjects {
			kept[subjects[i].name] = silenceUnmonitored
		}
	}
	if err := r.recordSilences(ctx, cluster, list.Items, subjects, kept, changing); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: nextSilenceLook(subjects, now)}, nil
}

func silenceSubjects(c *clusterv1.Cluster, machines []clusterv1.Machine, now time.Time) []silenceSubject {
	var out []silenceSubject
	if s, ok := ClusterSilence(c, machines, now); ok {
		out = append(out, silenceSubject{
			name: "cluster " + c.Namespace + "/" + c.Name, object: c, silence: s,
			matchers: []silenceMatcher{{Name: "alertname", Value: ".+", IsRegex: true, IsEqual: true}},
		})
	}
	for i := range machines {
		m := &machines[i]
		node := m.Status.NodeRef.Name
		if s, ok := MachineSilence(c, m, machines, now); ok && node != "" {
			out = append(out, silenceSubject{
				name: "machine " + m.Name, object: m, silence: s,
				matchers: []silenceMatcher{{Name: silenceNodeLabel, Value: node, IsEqual: true}},
			})
		}
	}
	return out
}

func nextSilenceLook(subjects []silenceSubject, now time.Time) time.Duration {
	var next time.Duration
	for i := range subjects {
		wait := silenceRenewal
		if !subjects[i].silence.Change {
			wait = max(subjects[i].silence.Until.Sub(now)+time.Second, time.Second)
		}
		if next == 0 || wait < next {
			next = wait
		}
	}
	return min(next, silenceBackoffMost)
}

func (r *SilenceReconciler) keepSilences(ctx context.Context, am AlertmanagerAPI, subjects []silenceSubject, now time.Time) (map[string]string, error) {
	existing, err := am.silences(ctx)
	if err != nil {
		return nil, err
	}
	ours := map[string]alertmanagerSilence{}
	for i := range existing {
		s := &existing[i]
		if _, isOurs := subjectOfComment(s.Comment); isOurs && s.CreatedBy == silenceCreator && s.Status.State != silenceExpired {
			ours[s.ID] = *s
		}
	}
	ids := map[string]string{}
	for i := range subjects {
		sub := &subjects[i]
		have := findSilence(ours, sub)
		id, err := r.setSilence(ctx, am, sub, have, now)
		if err != nil {
			return nil, err
		}
		ids[sub.name] = id
		if have != nil && id != have.ID {
			delete(ours, have.ID)
		}
	}
	for id := range ours {
		if subject, _ := subjectOfComment(ours[id].Comment); ids[subject] != id {
			if err := am.expire(ctx, id); err != nil {
				return nil, err
			}
		}
	}
	return ids, nil
}

func findSilence(ours map[string]alertmanagerSilence, sub *silenceSubject) *alertmanagerSilence {
	if have, ok := ours[sub.object.GetAnnotations()[SilenceIDAnnotation]]; ok {
		return &have
	}
	for id := range ours {
		if subject, _ := subjectOfComment(ours[id].Comment); subject == sub.name {
			have := ours[id]
			return &have
		}
	}
	return nil
}

func (*SilenceReconciler) setSilence(ctx context.Context, am AlertmanagerAPI, sub *silenceSubject, have *alertmanagerSilence, now time.Time) (string, error) {
	ends := sub.silence.Until
	if sub.silence.Change {
		ends = now.Add(changeSilenceFor)
	}
	want := alertmanagerSilence{Matchers: sub.matchers, StartsAt: now, EndsAt: ends, CreatedBy: silenceCreator, Comment: sub.comment()}
	if have != nil {
		if !sub.silence.Change && have.Comment == want.Comment && slices.Equal(have.Matchers, want.Matchers) && have.EndsAt.Sub(want.EndsAt).Abs() < time.Second {
			return have.ID, nil
		}
		want.ID, want.StartsAt = have.ID, have.StartsAt
	}
	return am.set(ctx, &want)
}

func silenceAnnotationChanges(o client.Object, subjects []silenceSubject, ids map[string]string, changing bool) map[string]any { //nolint:revive // changing is a fact about the cluster
	recorded, has := o.GetAnnotations()[SilenceIDAnnotation]
	i := slices.IndexFunc(subjects, func(s silenceSubject) bool { return s.object == o })
	set := map[string]any{}
	switch {
	case i >= 0:
		if ids[subjects[i].name] != recorded {
			set[SilenceIDAnnotation] = ids[subjects[i].name]
		}
	case has:
		set[SilenceIDAnnotation] = nil
		if o.GetAnnotations()[SilenceAnnotation] == SilenceChange && !changing {
			set[SilenceAnnotation] = nil
		}
	}
	return set
}

func (r *SilenceReconciler) recordSilences(ctx context.Context, c *clusterv1.Cluster, machines []clusterv1.Machine, subjects []silenceSubject, ids map[string]string, changing bool) error {
	objects := make([]client.Object, 0, 1+len(machines))
	objects = append(objects, c)
	for i := range machines {
		objects = append(objects, &machines[i])
	}
	for _, o := range objects {
		set := silenceAnnotationChanges(o, subjects, ids, changing)
		if len(set) == 0 {
			continue
		}
		raw, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: set}})
		if err != nil {
			return fmt.Errorf("encoding the silence annotations: %w", err)
		}
		if err := r.Client.Patch(ctx, o, client.RawPatch(types.MergePatchType, raw)); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("recording the silence of %s: %w", o.GetName(), err)
		}
	}
	return nil
}
