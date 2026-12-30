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

// etcdBackupLook is how often the appliance looks whether a snapshot of the management cluster's
// etcd is due.
const etcdBackupLook = time.Minute

// managementBackupsView is the backups of the management cluster's etcd, with the targets they
// may go to.
type managementBackupsView struct {
	*appliance.EtcdBackupStatus

	Targets []string `json:"targets"`
	// KeysStored tells that an access key is kept, which a change of the settings may keep.
	KeysStored bool `json:"keysStored"`
	// FollowsTarget tells that the key is the target's, LastKey that only the copy of it is at hand.
	FollowsTarget bool `json:"followsTarget"`
	LastKey       bool `json:"lastKey,omitempty"`
	// TargetKeys are the targets with a stored key, which the backups may take.
	TargetKeys []string `json:"targetKeys,omitempty"`
	// UnreadableSpecs are the stored specs a key replacement left alone because no known key opens them.
	UnreadableSpecs []string `json:"unreadableSpecs,omitempty"`
	// SpecWarning says that an import left stored specs that its keys cannot open.
	SpecWarning string `json:"specWarning,omitempty"`
	// SpecsUnstored are the clusters whose specs could not be stored.
	SpecsUnstored *unstoredSpecs `json:"specsUnstored,omitempty"`
}

// specsOlderThanImport words the warning of an export older than the last spec key replacement.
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

// managementSnapshotsView lists the snapshots in the target, or why it cannot.
type managementSnapshotsView struct {
	Snapshots []provisioner.EtcdSnapshot `json:"snapshots"`
	Error     string                     `json:"error,omitempty"`
}

// mayBackUpManagement answers for the appliance's backups: those who may set it up.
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

// checkPassphrase settles the try reservePassphrase held, counting it only when the passphrase was
// wrong, and answers for a failure.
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

// reservePassphrase holds one of the user's passphrase tries, refused once too many were wrong.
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

// rotateSpecKey replaces the recovery key that opens the stored specs' Secrets and re-seals them.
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

// takeManagementSnapshot takes a snapshot now, in the background. The backups' status shows it
// being taken and how it went.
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
		// Confirm restores although clusters are busy: they lose their changes since the snapshot.
		Confirm bool `json:"confirm"`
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
	// The run takes the ticket's whole life, so it starts on a renewed one.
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

// backUpManagementEtcd takes the management cluster's scheduled snapshots. It looks every minute.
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
