package ui

import (
	"context"
	"net/http"
	"time"
)

// finishApply finishes, with the signed-in user's session, what applied does after a successful
// apply when the interface restarted before it got through: the clusters leave Proxmox VE HA, and
// automatic upgrades are switched on. A failure is logged and tried again at a later request.
// It also renews automatic upgrades whose key a restore lost, a failed try once an hour.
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

// finishHA takes the clusters out of Proxmox VE HA where an apply still owes that. It tells
// whether the later steps may follow.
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

// renewUpgrades makes a new token for automatic upgrades whose key is lost, and records a failed try.
func (s *Server) renewUpgrades(ctx context.Context, u user) {
	s.upgradesAfterApply(ctx, u.ticket, "")
	if kept := s.Appliance.UnattendedOn(); kept != nil && kept.KeyLost {
		now := s.now()
		s.renewFailed.Store(&now)
	}
	s.Upgrades.wake()
}

const renewRetry = time.Hour

// upgradesKeyLost tells whether automatic upgrades wait for a new token that needs no passphrase
// and has not failed to be made within renewRetry.
func (s *Server) upgradesKeyLost() bool {
	a := s.Appliance
	kept := a.UnattendedOn()
	if s.Upgrades == nil || kept == nil || !kept.KeyLost || a.PassphraseRequired() {
		return false
	}
	failed := s.renewFailed.Load()
	return !a.UnattendedChoice().Off && (failed == nil || s.now().Sub(*failed) >= renewRetry)
}

// applyUnfinished tells whether an apply left a step undone. It is a few file reads, cheap enough
// for every request.
func (s *Server) applyUnfinished() bool {
	a := s.Appliance
	saved := a.SavedSettings()
	return a.UpgradesPending() || saved != nil && a.ReleasesHA(saved)
}

// finishUpgrades switches automatic upgrades on after an apply the interface restarted in. A kept
// passphrase has to be asked for, which a request does not carry, so that is left to the setting.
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
