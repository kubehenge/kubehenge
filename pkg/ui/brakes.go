package ui

import (
	"context"
	"errors"
	"net/http"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	deleteClusterAction = "delete_cluster"

	brakeEvery = 15 * time.Second
	// brakeLate is how far past its moment a delayed change may still run: one act before it can
	// hold the loop for actTimeout.
	brakeLate = actTimeout + time.Minute
)

var errStopUnsaved = errors.New("stopped, but not saved: a restart undoes it")

// delay starts what a new delayed request was to do first, or leaves it waiting for approval.
func (s *Server) delay(ctx context.Context, store *assist.Store, q *assist.Request, u user) (assist.Request, error) {
	ctx = context.WithValue(context.WithoutCancel(ctx), askedKey{}, q)
	if answersOf(q)[assist.AnswerBackup] == assist.BackupTakeFirst && s.demo == nil {
		if why := s.backUpFirst(ctx, store, q, u); why != "" {
			held, err := closed(store.Hold(ctx, q.ID, "no backup: "+why))
			if err == nil {
				s.tellWaiting(&held)
			}
			return held, err
		}
	}
	s.tell(q, "Delayed change")
	return closed(store.Request(ctx, q.ID))
}

// backUpFirst takes the backup a delayed change waits for, or answers why there is none.
func (s *Server) backUpFirst(ctx context.Context, store *assist.Store, q *assist.Request, u user) string {
	rep, err := replayOfRequest(q)
	if err != nil {
		return err.Error()
	}
	c := &clusterv1.Cluster{}
	if u.kube == nil || u.kube.Get(ctx, client.ObjectKey{Namespace: rep.Values["namespace"], Name: rep.Values["name"]}, c) != nil {
		return "the cluster cannot be read"
	}
	name, why := s.startBackup(ctx, u, c)
	if why != "" {
		return why
	}
	if _, err := closed(store.SetBackup(ctx, q.ID, name)); err != nil {
		return err.Error()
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
		case q.State == assist.Delayed && !now.Before(q.RunsAt) && (!q.Loses || store.Waited(q.ID)):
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
	if s.upgrading() {
		return nil
	}
	u, again, err := s.approverOf(ctx, store, q)
	if err != nil || again == "" && (u.ticket == nil || clusterBusy(ctx, u, q.Clusters)) {
		return err
	}
	claimed, err := store.Claim(ctx, q.ID, q.By, q.Note)
	switch {
	case errors.Is(err, assist.ErrCounter):
		_, finished := store.Finish(ctx, q.ID, assist.Failed, err.Error())
		return errors.Join(err, finished)
	case err != nil:
		return err //nolint:wrapcheck // the store's own words
	case again != "":
		s.approvers.Delete(q.ID)
		held, failed := closed(store.Postpone(ctx, q.ID, &assist.Later{Why: again}))
		if failed == nil {
			s.tellWaiting(&held)
		}
		return failed
	}
	_, err = s.act(ctx, store, &claimed, u, true)
	return err
}

// approverOf is who an approved change runs as, or why it has to be approved again. After a restart
// it goes on with a session of the approver or the assistant's token, whichever has the rights.
func (s *Server) approverOf(ctx context.Context, store *assist.Store, q *assist.Request) (user, string, error) {
	const restarted = "the interface restarted: approve again"
	kept, _ := s.approvers.Load(q.ID)
	if a, ok := kept.(approval); ok {
		u := a.u
		if sess := u.session; sess != nil {
			u.ticket = nil
			if !s.sessions.ended(sess, s.now()) {
				u.ticket = s.sessions.signedIn(ctx, sess)
			}
		}
		if u.ticket == nil {
			return u, "the approver signed out: approve again", nil
		}
		u, err := s.kubeUser(ctx, u)
		return u, "", err
	}
	if !q.Resumes() {
		return user{}, "", nil
	}
	for _, sess := range s.sessions.of(person(user{ticket: &pve.Ticket{Username: q.By}}), s.now()) {
		u := user{session: sess, ticket: s.sessions.signedIn(ctx, sess)}
		if u.ticket == nil {
			continue
		}
		u, err := s.kubeUser(ctx, u)
		if err != nil {
			return u, "", err
		}
		if s.cannotApprove(ctx, u, q) == "" {
			return u, "", nil
		}
	}
	grant, err := store.Grant(ctx, q.Grant)
	if err != nil {
		return user{}, "", err //nolint:wrapcheck // the store's own words
	}
	u, err := s.grantUser(ctx, store, grant)
	switch {
	case errors.Is(err, pve.ErrAuthentication):
		return u, restarted, nil
	case err != nil:
		return u, "", err
	case s.cannotApprove(ctx, u, q) != "":
		return u, restarted, nil
	}
	return u, "", nil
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
