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

// followUpgrade starts the management cluster's upgrade with the signed-in user's session, once per
// release, when the appliance has been upgraded and the cluster is behind. It starts what the
// Upgrade button starts, so every check and refusal is the same. Where automatic upgrades are on,
// it does so only for a run that stopped for want of an administrator, with the kept passphrase,
// and waits as the automatic run does.
func (s *Server) followUpgrade(r *http.Request, u user) {
	a := s.Appliance
	if a == nil || s.Upgrades == nil {
		return
	}
	starts, stopped := s.sessionStartDue()
	record, forget := a.RecordFollowed, a.ForgetFollowed
	due := func() bool { return a.Followed() != a.Release }
	// A session's start of a stopped run waits as the automatic run does.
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
	// The same list s.setup demands when it gets the saved settings.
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

// startWhenReady starts the upgrade unless it has to wait. A wait is not a start, so it records
// nothing and a later request looks again.
func (s *Server) startWhenReady(r *http.Request, u user, passphrase string, ready func() bool, forget func() error) {
	if ready() {
		s.startFollowing(r, u, passphrase, forget)
	}
}

// claimFollowing records the start, unless another request did meanwhile.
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

// sessionWaits is waitForManagementUpgrade, but a wait under a minute old stands without another look.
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

// sessionRestarts is how often a session starts again a run the appliance's restart cut off.
const sessionRestarts = 2

// sessionStartDue tells whether this release's automatic run waits for a session, and how often one
// started it already: it stopped because it changes what only an administrator may, or the
// session's run was cut off. A job a session's start answered already is not answered again.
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

// startFollowing posts the saved settings to the Upgrade button's handler. A refusal because the
// appliance is busy or upgrading is not a try: the next request tries again.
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
