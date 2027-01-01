package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const etcdBackupLook = time.Minute

type managementBackupsView struct {
	*appliance.EtcdBackupStatus

	SettingsStamp   string         `json:"settingsStamp"`
	Targets         []string       `json:"targets"`
	KeysStored      bool           `json:"keysStored"`
	FollowsTarget   bool           `json:"followsTarget"`
	LastKey         bool           `json:"lastKey,omitempty"`
	TargetKeys      []string       `json:"targetKeys,omitempty"`
	UnreadableSpecs []string       `json:"unreadableSpecs,omitempty"`
	SpecWarning     string         `json:"specWarning,omitempty"`
	SpecsUnstored   *unstoredSpecs `json:"specsUnstored,omitempty"`
}

func specsOlderThanImport(n int) string {
	if n == 0 {
		return ""
	}
	what := "stored specs cannot"
	if n == 1 {
		what = "stored spec cannot"
	}
	return fmt.Sprintf("This export predates the last key replacement, so %d %s be opened. A newer export is needed.", n, what)
}

type managementSnapshotsView struct {
	Snapshots []provisioner.EtcdSnapshot `json:"snapshots"`
	Error     string                     `json:"error,omitempty"`
}

func (s *Server) mayBackUpManagement(w http.ResponseWriter, r *http.Request, u user) bool {
	if s.Appliance == nil {
		writeError(w, http.StatusNotFound, "the management cluster's backups are the appliance's")
		return false
	}
	return s.require(w, r, u, "/", setupPrivileges...)
}

func (s *Server) managementBackups(w http.ResponseWriter, r *http.Request, u user) {
	if !s.mayBackUpManagement(w, r, u) {
		return
	}
	writeJSON(w, http.StatusOK, s.managementBackupsOf(r.Context()))
}

func (s *Server) managementBackupsOf(ctx context.Context) managementBackupsView {
	a := s.Appliance
	v := managementBackupsView{EtcdBackupStatus: a.EtcdBackups(), Targets: []string{}, KeysStored: a.EtcdBackupKeysStored()}
	v.SettingsStamp = backupsStamp(v.Settings)
	v.SpecsUnstored = s.specFailures.shown()
	v.FollowsTarget, v.LastKey = a.EtcdBackupKey(ctx)
	v.TargetKeys = slices.Sorted(maps.Keys(s.targetKeys(ctx)))
	if saved := a.SavedSettings(); saved != nil {
		for _, t := range saved.BackupTargets {
			v.Targets = append(v.Targets, t.Name)
		}
	}
	return v
}

func backupsStamp(saved *appliance.EtcdBackupSettings) string {
	var set appliance.EtcdBackupSettings
	if saved != nil {
		set = appliance.EtcdBackupSettings{Target: saved.Target, EveryHours: saved.EveryHours, Keep: saved.Keep, SpecRecipients: saved.SpecRecipients}
	}
	return appliance.Stamp(set)
}

func (s *Server) managementSnapshots(w http.ResponseWriter, r *http.Request, u user) {
	if !s.mayBackUpManagement(w, r, u) {
		return
	}
	list, err := s.Appliance.ListEtcdSnapshots(r.Context())
	v := managementSnapshotsView{Snapshots: slices.Clip(list)}
	if v.Snapshots == nil {
		v.Snapshots = []provisioner.EtcdSnapshot{}
	}
	if err != nil {
		v.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, v)
}

func checkPassphrase(w http.ResponseWriter, done func(wrong, right bool), err error) bool {
	done(errors.Is(err, appliance.ErrPassphrase), err == nil)
	switch {
	case errors.Is(err, appliance.ErrPassphrase):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, appliance.ErrBusy):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		return true
	}
	return false
}

func (s *Server) reservePassphrase(w http.ResponseWriter, u user) (func(wrong, right bool), bool) {
	done, wait := s.limiter.reserve(passphraseCount(u))
	if wait > 0 {
		tooMany(w, passphrasesWrong, wait)
	}
	return done, wait <= 0
}

func (s *Server) configureManagementBackups(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Target          string   `json:"target"`
		EveryHours      int      `json:"everyHours"`
		Keep            int      `json:"keep"`
		AccessKeyID     string   `json:"accessKeyID"`
		SecretAccessKey string   `json:"secretAccessKey"`
		Passphrase      string   `json:"passphrase"`
		SpecRecipients  []string `json:"specRecipients"`
		UseTargetKey    bool     `json:"useTargetKey"`
	}
	if !readJSON(w, r, &req) || !s.mayBackUpManagement(w, r, u) {
		return
	}
	a := s.Appliance
	if !a.Ready() {
		writeError(w, http.StatusConflict, "there is no management cluster to back up yet")
		return
	}
	settings := appliance.EtcdBackupSettings{
		Target: req.Target, EveryHours: req.EveryHours, Keep: req.Keep, By: u.ticket.Username, Since: time.Now(),
		SpecRecipients: req.SpecRecipients,
	}
	s.backupsSaving.Lock()
	defer s.backupsSaving.Unlock()
	if changedSince(w, r, backupsStamp(a.EtcdBackups().Settings), "the backup settings changed meanwhile. Reload and try again") {
		return
	}
	done, ok := s.reservePassphrase(w, u)
	if !ok {
		return
	}
	err := a.ConfigureEtcdBackups(r.Context(), &settings, req.AccessKeyID, req.SecretAccessKey, req.Passphrase, req.UseTargetKey)
	if !checkPassphrase(w, done, err) {
		return
	}
	s.Log.Info("management cluster backups set up", "user", u.ticket.Username, "target", req.Target)
	writeJSON(w, http.StatusOK, s.managementBackupsOf(r.Context()))
}

func (s *Server) rotateSpecKey(w http.ResponseWriter, r *http.Request, u user) {
	if !s.mayBackUpManagement(w, r, u) {
		return
	}
	unreadable, err := s.Appliance.RotateSpecKey(r.Context())
	if errors.Is(err, appliance.ErrNoEtcdBackups) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Log.Info("recovery key for stored specs replaced", "user", u.ticket.Username, "unreadable", len(unreadable))
	v := s.managementBackupsOf(r.Context())
	v.UnreadableSpecs = unreadable
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) stopManagementBackups(w http.ResponseWriter, r *http.Request, u user) {
	if !s.mayBackUpManagement(w, r, u) {
		return
	}
	if err := s.Appliance.StopEtcdBackups(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Log.Info("management cluster backups switched off", "user", u.ticket.Username)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) takeManagementSnapshot(w http.ResponseWriter, r *http.Request, u user) {
	if !s.mayBackUpManagement(w, r, u) {
		return
	}
	err := s.Appliance.StartEtcdSnapshot(r.Context())
	if errors.Is(err, appliance.ErrNoEtcdBackups) || errors.Is(err, appliance.ErrEtcdSnapshotTaking) ||
		errors.Is(err, appliance.ErrEtcdRecovering) || errors.Is(err, appliance.ErrEtcdRemoving) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Log.Info("management cluster snapshot asked for", "user", u.ticket.Username)
	writeJSON(w, http.StatusAccepted, s.managementBackupsOf(r.Context()))
}

func (s *Server) snapshotManagement(ctx context.Context, now time.Time) {
	taken, err := s.Appliance.TakeScheduledEtcdSnapshot(ctx, now)
	if errors.Is(err, appliance.ErrNoSnapshotDue) {
		return
	}
	if err != nil {
		s.Log.Error("management cluster snapshot", "error", err)
		return
	}
	s.Log.Info("management cluster snapshot taken", "snapshot", taken.Name)
}

func (s *Server) restoreManagementEtcd(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Passphrase string `json:"passphrase"`
		Confirm    bool   `json:"confirm"`
	}
	if !readJSON(w, r, &req) || !s.mayBackUpManagement(w, r, u) {
		return
	}
	if busy := s.busyClusters(r.Context()); len(busy) > 0 && !req.Confirm {
		writeError(w, http.StatusConflict, fmt.Sprintf("%d clusters are busy: %s. Confirm to restore anyway", len(busy), strings.Join(busy, ", ")))
		return
	}
	done, ok := s.reservePassphrase(w, u)
	if !ok {
		return
	}
	ticket, err := s.Accounts.Renew(r.Context(), u.ticket)
	if err != nil {
		done(false, false)
		s.proxmoxError(w, r, err)
		return
	}
	name := r.PathValue("name")
	err = s.Appliance.RestoreEtcd(r.Context(), name, req.Passphrase, ticket)
	if jobConflict(err) {
		done(false, false)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !checkPassphrase(w, done, err) {
		return
	}
	s.Log.Warn("management cluster etcd restore started", "user", u.ticket.Username, "snapshot", name)
	writeJSON(w, http.StatusAccepted, s.Appliance.Current())
}

func (s *Server) backUpManagementEtcd(ctx context.Context) {
	a := s.Appliance
	if a == nil {
		return
	}
	t := time.NewTicker(etcdBackupLook)
	defer t.Stop()
	for {
		s.refreshTargetKey(ctx)
		if now := time.Now(); a.EtcdBackupDue(now) {
			s.snapshotManagement(ctx, now)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
