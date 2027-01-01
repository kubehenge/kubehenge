package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func (s *Server) followUpgrade(r *http.Request, u user) {
	a := s.Appliance
	if a == nil || s.Upgrades == nil {
		return
	}
	starts, stopped := s.sessionStartDue()
	record, forget := a.RecordFollowed, a.ForgetFollowed
	due := func() bool { return a.Followed() != a.Release }
	wait := func() bool { return false }
	if stopped {
		before, job := a.SessionAnswered(), a.Current()
		wait = s.sessionWaits
		record = func(release string) error { return a.RecordSessionStarts(release, starts+1, job.Started) }
		forget = func() error { return a.RecordSessionStarts(a.Release, starts, before) }
		due = func() bool { return a.SessionStarts(a.Release) == starts }
	}
	if !stopped && (!due() || s.unattendedOn() || a.PassphraseRequired()) {
		return
	}
	if mu := s.managementUpgrade(); mu == nil || !mu.Behind || a.Holding() != "" || a.Busy() {
		return
	}
	saved := a.SavedSettings()
	if saved == nil {
		return
	}
	privs, err := s.Accounts.Privileges(r.Context(), u.ticket, "/")
	if err != nil {
		return
	}
	run := *saved
	s.leaveEtcdRestoreOff(&run, privs)
	if !privs.Has(runPrivileges(saved.ProxmoxHA || a.ReleasesHA(saved), run.RestoresEtcd())...) {
		return
	}
	var passphrase string
	if stopped && a.PassphraseRequired() {
		if passphrase, err = a.UnattendedPassphrase(); err != nil {
			return
		}
	}
	ctx := context.WithoutCancel(r.Context())
	ready := func() bool { return !wait() && s.claimFollowing(ctx, due, record) }
	s.finishing.Go(func() { s.startWhenReady(r, u, passphrase, ready, forget) })
}

func (s *Server) startWhenReady(r *http.Request, u user, passphrase string, ready func() bool, forget func() error) {
	if ready() {
		s.startFollowing(r, u, passphrase, forget)
	}
}

func (s *Server) claimFollowing(ctx context.Context, due func() bool, record func(string) error) bool {
	s.followMu.Lock()
	defer s.followMu.Unlock()
	if !due() {
		return false
	}
	if err := record(s.Appliance.Release); err != nil {
		s.Log.ErrorContext(ctx, "recording the management cluster's upgrade", "error", err)
		return false
	}
	return true
}

func (s *Server) sessionWaits() bool {
	if w := s.upgradeWait.Load(); w != nil && s.now().Sub(w.at) < time.Minute {
		return true
	}
	return s.waitForManagementUpgrade()
}

func (s *Server) undoFollowing(ctx context.Context, forget func() error) {
	s.followMu.Lock()
	defer s.followMu.Unlock()
	if err := forget(); err != nil {
		s.Log.ErrorContext(ctx, "undoing the record of the management cluster's upgrade", "error", err)
	}
}

const sessionRestarts = 2

func (s *Server) sessionStartDue() (int, bool) {
	a := s.Appliance
	if a.Followed() != a.Release || !s.unattendedOn() {
		return 0, false
	}
	j, starts := a.Current(), a.SessionStarts(a.Release)
	if j == nil || starts > sessionRestarts || starts > 0 && j.Started.Equal(a.SessionAnswered()) {
		return starts, false
	}
	if j.Automatic {
		return starts, j.State == appliance.StateFailed && j.Error == appliance.ErrNeedsAdministrator.Error()
	}
	return starts, starts > 0 && j.CutOff()
}

func (s *Server) startFollowing(r *http.Request, u user, passphrase string, forget func() error) {
	a := s.Appliance
	ctx := context.WithoutCancel(r.Context())
	body, err := json.Marshal(map[string]any{"settings": a.SavedSettings().Redacted(), "passphrase": passphrase})
	if err != nil {
		s.Log.Error("encoding the management cluster's upgrade", "error", err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/api/setup", bytes.NewReader(body))
	if err != nil {
		s.Log.Error("making the management cluster's upgrade request", "error", err)
		return
	}
	req.Header, req.Host, req.RemoteAddr = r.Header.Clone(), r.Host, r.RemoteAddr
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.setup(rec, req, u)
	if rec.Code < http.StatusBadRequest {
		return
	}
	answer := strings.TrimSpace(rec.Body.String())
	s.Log.WarnContext(ctx, "the management cluster's upgrade did not start on its own", "user", u.ticket.Username, "status", rec.Code, "answer", answer)
	busy := []error{appliance.ErrBusy, appliance.ErrTemplateBusy, appliance.ErrUpgrading}
	if rec.Code != http.StatusConflict || !slices.ContainsFunc(busy, func(e error) bool { return strings.Contains(answer, e.Error()) }) {
		return
	}
	s.undoFollowing(ctx, forget)
}
