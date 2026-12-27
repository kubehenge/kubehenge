package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

// followUpgrade starts the management cluster's upgrade with the signed-in user's session, once per
// release, when the appliance has been upgraded and the cluster is behind. It starts what the
// Upgrade button starts, so every check and refusal is the same. Where automatic upgrades are on,
// it does so only for a run that stopped for want of an administrator, with the kept passphrase.
func (s *Server) followUpgrade(r *http.Request, u user) {
	a := s.Appliance
	if a == nil || s.Upgrades == nil {
		return
	}
	followed, record, forget := a.Followed, a.RecordFollowed, a.ForgetFollowed
	stopped := s.stoppedForAdministrator()
	if stopped {
		followed, record, forget = a.SessionFollowed, a.RecordSessionFollowed, a.ForgetSessionFollowed
	}
	if followed() == a.Release || !stopped && (s.unattendedOn() || a.PassphraseRequired()) {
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
	if err != nil || !privs.Has(runPrivileges(saved.ProxmoxHA || a.ReleasesHA(saved), saved.EtcdRestore)...) {
		return
	}
	var passphrase string
	if stopped && a.PassphraseRequired() {
		if passphrase, err = a.UnattendedPassphrase(); err != nil {
			return
		}
	}
	s.followMu.Lock()
	defer s.followMu.Unlock()
	if followed() == a.Release {
		return
	}
	if err := record(a.Release); err != nil {
		s.Log.ErrorContext(r.Context(), "recording the management cluster's upgrade", "error", err)
		return
	}
	go s.startFollowing(r, u, passphrase, forget)
}

// stoppedForAdministrator tells whether this release's automatic run stopped because it changes
// what only an administrator may.
func (s *Server) stoppedForAdministrator() bool {
	a := s.Appliance
	if a.Followed() != a.Release || !s.unattendedOn() {
		return false
	}
	j := a.Current()
	return j != nil && j.Automatic && j.State == "failed" && j.Error == appliance.ErrNeedsAdministrator.Error()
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
	s.followMu.Lock()
	defer s.followMu.Unlock()
	if err := forget(); err != nil {
		s.Log.ErrorContext(ctx, "undoing the record of the management cluster's upgrade", "error", err)
	}
}
