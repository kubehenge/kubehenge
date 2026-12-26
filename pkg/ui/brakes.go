package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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
	brakeLate         = actTimeout + time.Minute
	backupNotComplete = "the backup is not complete"
)

var errStopUnsaved = errors.New("stopped, but not saved: a restart undoes it")

// delay holds a new delayed request to what its brakes need, or leaves it waiting for approval.
func (s *Server) delay(ctx context.Context, store *assist.Store, q *assist.Request, u user) (assist.Request, error) {
	ctx = context.WithoutCancel(ctx)
	if q.Action == deleteClusterAction {
		if why := s.backUpFirst(ctx, store, q, u); why != "" {
			held, err := closed(store.Hold(ctx, q.ID, why))
			if err == nil {
				s.tellWaiting(&held)
			}
			return held, err
		}
	}
	s.tell(q, "Delayed change")
	return closed(store.Request(ctx, q.ID))
}

// deletionHold is why the cluster may not be deleted without a person, or "".
func deletionHold(ctx context.Context, u user, q *assist.Request) (*clusterv1.Cluster, string) {
	rep, err := replayOfRequest(q)
	if err != nil {
		return nil, err.Error()
	}
	c := &clusterv1.Cluster{}
	key := client.ObjectKey{Namespace: rep.Values["namespace"], Name: rep.Values["name"]}
	if u.kube == nil || u.kube.Get(ctx, key, c) != nil {
		return nil, "the cluster cannot be read"
	}
	return c, ""
}

// backUpFirst takes the backup a delayed deletion waits for. It answers why it cannot be delayed.
func (s *Server) backUpFirst(ctx context.Context, store *assist.Store, q *assist.Request, u user) string {
	c, why := deletionHold(ctx, u, q)
	if why != "" || !backupsOf(c).Enabled {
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
	c, why := deletionHold(ctx, u, q)
	if why != "" || !backupsOf(c).Enabled {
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

// brake runs the delayed changes whose moment has come, and the approved ones that waited.
func (s *Server) brake(ctx context.Context) {
	store := s.grants
	restarted, err := store.Restarted(ctx)
	if err != nil {
		s.Log.ErrorContext(ctx, "delayed changes were not read", "error", err)
		return
	}
	for i := range restarted {
		s.tell(&restarted[i], "Delayed change")
	}
	requests, err := store.Requests(ctx)
	if err != nil {
		s.Log.ErrorContext(ctx, "delayed changes were not read", "error", err)
		return
	}
	now := s.now()
	for i := range requests {
		q := &requests[i]
		var err error
		switch {
		case q.State == assist.Delayed && !now.Before(q.RunsAt) && store.Waited(q.ID):
			err = s.runDelayed(ctx, store, q, now)
		case q.State == assist.Waiting && q.By != "":
			err = s.runApproved(ctx, store, q)
		}
		if err != nil {
			s.Log.ErrorContext(ctx, "a change did not run", "request", q.ID, "error", err)
		}
	}
}

// runApproved runs an approved change that a busy cluster held back, as who approved it.
func (s *Server) runApproved(ctx context.Context, store *assist.Store, q *assist.Request) error {
	kept, ok := s.approvers.Load(q.ID)
	if !ok || s.upgrading() {
		return nil
	}
	u, ok := kept.(user)
	if !ok {
		return nil
	}
	if sess := u.session; sess != nil {
		u.ticket = nil
		if !s.sessions.ended(sess, s.now()) {
			u.ticket = s.sessions.signedIn(ctx, sess)
		}
	}
	signedOut := u.ticket == nil
	if !signedOut {
		var err error
		if u, err = s.kubeUser(ctx, u); err != nil {
			return err
		}
		if clusterBusy(ctx, u, q.Clusters) {
			return nil
		}
	}
	claimed, err := store.Claim(ctx, q.ID, q.By, q.Note)
	if err != nil {
		return err //nolint:wrapcheck // the store's own words
	}
	if signedOut {
		s.approvers.Delete(q.ID)
		held, failed := closed(store.Postpone(ctx, q.ID, &assist.Later{Why: "the approver signed out: approve again"}))
		if failed == nil {
			s.tellWaiting(&held)
		}
		return failed
	}
	_, err = s.act(ctx, store, &claimed, u, true)
	return err
}

func (s *Server) runDelayed(ctx context.Context, store *assist.Store, q *assist.Request, now time.Time) error {
	u, why := s.stillDue(ctx, store, q, now)
	if why == "" && q.Held != "" && clusterBusy(ctx, u, q.Clusters) {
		return nil
	}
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
	case q.Held == "" && now.Sub(q.RunsAt) > brakeLate:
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
