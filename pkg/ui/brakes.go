package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	deleteClusterAction = "delete_cluster"

	brakeEvery = 15 * time.Second
	// brakeLate is how far past its moment a delayed change may still run: one act before it can
	// hold the loop for actTimeout.
	brakeLate = actTimeout + time.Minute
	// backupCutHold is how long a weakened backup setting keeps a deletion waiting for approval.
	backupCutHold     = 7 * 24 * time.Hour
	noticeTimeout     = 10 * time.Second
	classTimeout      = 10 * time.Second
	backupNotComplete = "the backup is not complete"
)

var backupVariables = []string{"backups", "etcdSnapshots", "csi"}

var errStopUnsaved = errors.New("stopped, but not saved: a restart undoes it")

// delay holds a new delayed request to what its brakes need, or leaves it waiting for approval.
func (s *Server) delay(ctx context.Context, store *assist.Store, q *assist.Request, u user) (assist.Request, error) {
	ctx = context.WithoutCancel(ctx)
	why := ""
	if q.Action == deleteClusterAction {
		why = s.backUpFirst(ctx, store, q, u)
	}
	if why == "" && !s.tellDelayed(ctx, q) {
		why = "no notification target answers"
	}
	if why == "" {
		return closed(store.Request(ctx, q.ID))
	}
	held, err := closed(store.Hold(ctx, q.ID, why))
	if err != nil {
		return held, err
	}
	s.tellWaiting(&held)
	return held, nil
}

// deletionHold is why the cluster may not be deleted without a person, or "".
func (s *Server) deletionHold(ctx context.Context, u user, q *assist.Request) (*clusterv1.Cluster, string) {
	rep, err := replayOfRequest(q)
	if err != nil {
		return nil, err.Error()
	}
	c := &clusterv1.Cluster{}
	key := client.ObjectKey{Namespace: rep.Values["namespace"], Name: rep.Values["name"]}
	if u.kube == nil || u.kube.Get(ctx, key, c) != nil {
		return nil, "the cluster cannot be read"
	}
	if !backupsOf(c).Enabled {
		return nil, "the cluster has no backup target"
	}
	weakened, err := s.seeBackups(ctx, u.kube, c)
	switch {
	case err != nil:
		return nil, "the backup settings cannot be checked"
	case !weakened.IsZero() && s.now().Sub(weakened) < backupCutHold:
		return nil, "a backup setting was weakened in the last seven days"
	}
	return c, ""
}

// backUpFirst takes the backup a delayed deletion waits for. It answers why it cannot be delayed.
func (s *Server) backUpFirst(ctx context.Context, store *assist.Store, q *assist.Request, u user) string {
	c, why := s.deletionHold(ctx, u, q)
	if why != "" {
		return why
	}
	backUp, err := assist.ReplayOf("back_up_cluster", &assist.Args{Namespace: c.Namespace, Cluster: c.Name})
	if err != nil {
		return err.Error()
	}
	a, err := s.serve(ctx, u, &backUp, 0)
	if err != nil {
		return err.Error()
	}
	var made backupView
	if a.status != http.StatusCreated || json.Unmarshal(a.body.Bytes(), &made) != nil || made.Name == "" {
		return "no backup: " + a.refusal()
	}
	if _, err := closed(store.SetBackup(ctx, q.ID, made.Name)); err != nil {
		return err.Error()
	}
	return ""
}

// backupHold is why the backup taken for a deletion does not let it run, or "".
func (s *Server) backupHold(ctx context.Context, u user, q *assist.Request) string {
	c, why := s.deletionHold(ctx, u, q)
	if why != "" {
		return why
	}
	if q.Backup == "" {
		return backupNotComplete
	}
	ctx, cancel := context.WithTimeout(ctx, veleroTimeout)
	defer cancel()
	v, _, err := s.velero(ctx, u, c, provisioner.IdentityBackups)
	if err != nil || v == nil {
		return backupNotComplete
	}
	o, err := v.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace).Get(ctx, q.Backup, metav1.GetOptions{})
	if err != nil || backupOf(o).Phase != veleroCompleted {
		return backupNotComplete
	}
	return ""
}

// without drops the backup a deletion took itself, which the preview it was asked with lacks.
func (p *preview) without(backup string) {
	if backup == "" {
		return
	}
	p.Read = slices.DeleteFunc(p.Read, func(o previewObject) bool {
		return o.Kind == "Backup" && (o.Name == backup || strings.HasSuffix(o.Name, "/"+backup))
	})
	p.Kept = slices.DeleteFunc(p.Kept, func(i previewItem) bool { return i.Kind == "Backup" && i.Name == backup })
}

// tellDelayed sends the notice of a delayed request at once, and tells whether a target took it.
func (s *Server) tellDelayed(ctx context.Context, q *assist.Request) bool {
	s.notifier.mu.Lock()
	targets := slices.Clone(s.notifier.targets)
	s.notifier.mu.Unlock()
	notice := s.requestNotice(q, "Delayed change")
	var failed []string
	for _, t := range targets {
		msg := notice
		sendCtx, cancel := context.WithTimeout(ctx, noticeTimeout)
		if err := t.Send(sendCtx, &msg); err != nil {
			s.Log.WarnContext(ctx, "a notification was not sent", "target", t.Kind(), "error", err)
			failed = append(failed, t.Kind())
		}
		cancel()
	}
	if len(failed) == len(targets) {
		return false
	}
	if len(failed) > 0 {
		s.notifier.mu.Lock()
		defer s.notifier.mu.Unlock()
		s.queueNotice(&notice, failed)
	}
	return true
}

func (s *Server) brakeLoop(ctx context.Context) {
	if s.grants == nil {
		return
	}
	for {
		s.brake(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(brakeEvery):
		}
	}
}

// brake notes the backup settings and runs the delayed changes whose moment has come.
func (s *Server) brake(ctx context.Context) {
	store := s.grants
	s.seeClusters(ctx, s.currentKube())
	requests, err := store.Requests(ctx)
	if err != nil {
		s.Log.ErrorContext(ctx, "delayed changes were not read", "error", err)
		return
	}
	now := s.now()
	for i := range requests {
		if q := &requests[i]; q.State == assist.Delayed && !now.Before(q.RunsAt) && store.Waited(q.ID) {
			if err := s.runDelayed(ctx, store, q, now); err != nil {
				s.Log.ErrorContext(ctx, "a delayed change did not run", "request", q.ID, "error", err)
			}
		}
	}
}

func (s *Server) runDelayed(ctx context.Context, store *assist.Store, q *assist.Request, now time.Time) error {
	u, why := s.stillDue(ctx, store, q, now)
	if why != "" {
		held, err := closed(store.Hold(ctx, q.ID, why))
		if err == nil {
			s.tellWaiting(&held)
		}
		return err
	}
	claimed, err := store.Due(ctx, q.ID)
	switch {
	case errors.Is(err, assist.ErrCounter):
		_, finished := store.Finish(ctx, q.ID, assist.Failed, err.Error())
		return errors.Join(err, finished)
	case err != nil:
		return err //nolint:wrapcheck // the store's own words
	}
	_, err = s.act(ctx, store, &claimed, u, false)
	return err
}

// stillDue is who a delayed change runs as, or why it waits for approval instead.
func (s *Server) stillDue(ctx context.Context, store *assist.Store, q *assist.Request, now time.Time) (user, string) {
	switch {
	case now.Sub(q.RunsAt) > brakeLate:
		return user{}, "the interface did not answer in time"
	case s.upgrading():
		return user{}, "Kubehenge is upgrading"
	}
	grant, err := store.Grant(ctx, q.Grant)
	if err != nil {
		return user{}, err.Error()
	}
	u, err := s.grantUser(ctx, store, grant)
	if err != nil {
		return user{}, err.Error()
	}
	if q.Action == deleteClusterAction {
		return u, s.backupHold(ctx, u, q)
	}
	return u, ""
}

// seeClusters notes every cluster's backup settings, so that a cut is known later.
func (s *Server) seeClusters(ctx context.Context, kube client.Client) {
	if kube == nil || s.grants == nil {
		return
	}
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		s.Log.WarnContext(ctx, "backup settings were not read", "error", err)
		return
	}
	for i := range list.Items {
		c := &list.Items[i]
		if !provisioner.Owns(c, s.ClassNamespace) {
			continue
		}
		if _, err := s.seeBackups(ctx, kube, c); err != nil {
			s.Log.WarnContext(ctx, "backup settings were not noted", "error", err)
		}
	}
}

// seeBackups notes the cluster's backup settings and answers when they were last weakened.
func (s *Server) seeBackups(ctx context.Context, kube client.Client, c *clusterv1.Cluster) (time.Time, error) {
	seen := map[string]any{}
	for _, name := range backupVariables {
		var v any
		if raw := variableValue(c, name); raw != nil && json.Unmarshal(raw, &v) == nil {
			seen[name] = v
		}
	}
	now, err := json.Marshal(seen)
	if err != nil {
		return time.Time{}, fmt.Errorf("writing the backup settings: %w", err)
	}
	bounded, cancel := context.WithTimeout(ctx, classTimeout)
	defer cancel()
	class := &clusterv1.ClusterClass{}
	unread := kube.Get(bounded, client.ObjectKey{Namespace: s.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class)
	cut := func(was string) bool {
		if unread != nil {
			return true
		}
		before, after := withVariables(c, was), withVariables(c, string(now))
		return slices.ContainsFunc(assist.Classify(before, after, class), func(ch assist.Change) bool { return ch.Lost })
	}
	cluster := client.ObjectKeyFromObject(c).String() + " " + string(c.UID)
	return s.grants.SeeBackups(ctx, cluster, string(now), cut) //nolint:wrapcheck // the store's own words
}

// withVariables is the cluster with only the variables of settings.
func withVariables(c *clusterv1.Cluster, settings string) *clusterv1.Cluster {
	values := map[string]json.RawMessage{}
	out := c.DeepCopy()
	out.Spec.Topology.Variables = nil
	if json.Unmarshal([]byte(settings), &values) != nil {
		return out
	}
	for _, name := range backupVariables {
		if raw, ok := values[name]; ok {
			v := clusterv1.ClusterVariable{Name: name}
			v.Value.Raw = raw
			out.Spec.Topology.Variables = append(out.Spec.Topology.Variables, v)
		}
	}
	return out
}

// stopAssistants stops every grant of the person, and ends with them what waits or is delayed.
func (s *Server) stopAssistants(w http.ResponseWriter, r *http.Request, u user) {
	s.stop(w, r, u, func(ctx context.Context) ([]string, error) { return s.grants.StopAll(ctx, person(u)) })
}

// stopAllAssistants does the same for everybody.
func (s *Server) stopAllAssistants(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	s.stop(w, r, u, s.grants.StopEveryone)
}

func (s *Server) stop(w http.ResponseWriter, r *http.Request, u user, end func(context.Context) ([]string, error)) {
	ids, err := end(r.Context())
	if err = s.ended(r.Context(), ids, err); err != nil {
		s.assistantError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "assistants stopped", "user", u.ticket.Username, "stopped", len(ids))
	writeJSON(w, http.StatusOK, map[string]int{"stopped": len(ids)})
}
