package ui

import (
	"context"
	"net/http"
	"time"
)

func (s *Server) finishApply(r *http.Request, u user) {
	a := s.Appliance
	if a == nil || !a.Ready() || a.Busy() || !s.applyUnfinished() && !s.upgradesKeyLost() {
		return
	}
	privs, err := s.Accounts.Privileges(r.Context(), u.ticket, "/")
	if err != nil {
		return
	}
	haAllowed, upgradesAllowed := privs.Has(haPrivilege), privs.Has(setupPrivileges...)
	if !haAllowed && !upgradesAllowed || !s.finishMu.TryLock() {
		return
	}
	s.finishing.Go(func() { //nolint:contextcheck // the work outlives the request on purpose
		defer s.finishMu.Unlock()
		ctx := context.WithoutCancel(r.Context())
		if a.Busy() {
			return
		}
		if haAllowed && !s.finishHA(ctx, u) {
			return
		}
		switch {
		case !upgradesAllowed:
		case a.UpgradesPending():
			s.finishUpgrades(ctx, u)
		case s.upgradesKeyLost():
			s.renewUpgrades(ctx, u)
		}
	})
}

func (s *Server) finishHA(ctx context.Context, u user) bool {
	a := s.Appliance
	saved := a.SavedSettings()
	if saved == nil || !a.ReleasesHA(saved) {
		return true
	}
	if err := s.releaseHA(ctx, u.ticket); err != nil {
		s.Log.ErrorContext(ctx, "removing the clusters from Proxmox VE HA", "user", u.ticket.Username, "error", err)
		return false
	}
	if err := a.HAReleased(); err != nil {
		s.Log.ErrorContext(ctx, "recording that HA is off", "error", err)
		return false
	}
	return true
}

func (s *Server) renewUpgrades(ctx context.Context, u user) {
	s.upgradesAfterApply(ctx, u.ticket, "")
	if kept := s.Appliance.UnattendedOn(); kept != nil && kept.KeyLost {
		now := s.now()
		s.renewFailed.Store(&now)
	}
	s.Upgrades.wake()
}

const renewRetry = time.Hour

func (s *Server) upgradesKeyLost() bool {
	a := s.Appliance
	kept := a.UnattendedOn()
	if s.Upgrades == nil || kept == nil || !kept.KeyLost || a.PassphraseRequired() {
		return false
	}
	failed := s.renewFailed.Load()
	return !a.UnattendedChoice().Off && (failed == nil || s.now().Sub(*failed) >= renewRetry)
}

func (s *Server) applyUnfinished() bool {
	a := s.Appliance
	saved := a.SavedSettings()
	return a.UpgradesPending() || saved != nil && a.ReleasesHA(saved)
}

func (s *Server) finishUpgrades(ctx context.Context, u user) {
	a := s.Appliance
	if a.PassphraseRequired() {
		if c := a.UnattendedChoice(); !c.Off {
			c.Failed = "Off: the apply did not get to switch them on. Switch them on here, with the passphrase."
			if err := a.ChooseUnattended(c); err != nil {
				s.Log.ErrorContext(ctx, "recording automatic upgrades of the management cluster", "error", err)
				return
			}
		}
	} else {
		s.upgradesAfterApply(ctx, u.ticket, "")
	}
	if err := a.UpgradesSettled(); err != nil {
		s.Log.ErrorContext(ctx, "recording that automatic upgrades were looked at", "error", err)
	}
}
