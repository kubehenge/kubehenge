package ui

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/release"
)

// Upgrades are the appliance's own: the interface finds newer signed releases and asks the
// updater, which runs as root, to install one. It never replaces software itself.
type Upgrades struct {
	Spool appliance.Spool
	// Index is the signed release index's URL.
	Index string
	HTTP  *http.Client
	// SettingsPath keeps the automatic upgrade policy.
	SettingsPath string
	Now          func() time.Time
	// Current is the installed release and Keys the release keys, as the updater has them.
	Current string
	Keys    []ed25519.PublicKey

	mu      sync.Mutex
	cached  *release.Index
	fetched time.Time
	lastErr string
	// checked is when the release index was last asked for, whether it answered or not.
	checked time.Time
	lastRun time.Time
	changed chan struct{}

	// lastManagement is when an automatic apply of the management cluster last started.
	lastManagement time.Time

	// asked is when this interface last asked the updater for an upgrade, and target the release
	// it named. They hold until the updater reports on it.
	asked  time.Time
	target string
	// ended is set once the sessions were ended for the upgrade the updater reports under way.
	ended bool
}

// UpgradeSettings is the automatic upgrade policy: how far, and at which hour of the day in which
// time zone.
type UpgradeSettings struct {
	Policy release.Policy `json:"policy"`
	Hour   int            `json:"hour"`
	// TimeZone is an IANA time zone. The appliance's own clock has none anyone chose.
	TimeZone string `json:"timeZone"`
}

const (
	// defaultUpgradeHour is a night hour, when the fewest are at work.
	defaultUpgradeHour = 3
	// shownIndexAge is how old an index may be to show what is available. One to act on is always
	// fetched afresh.
	shownIndexAge = time.Minute
	// privateFile is the mode of the files only the interface's own user reads.
	privateFile os.FileMode = 0o600
	// oncePerDay is the least time between two automatic runs of a kind: a day, less what the hour
	// they start in allows.
	oncePerDay = 20 * time.Hour
	// askedFor is how long an upgrade just asked for counts as under way when the updater has not
	// said anything about it, so an updater that is not running never locks the interface.
	askedFor = 2 * time.Minute
	// stateIdle is the state of an interface with no upgrade under way.
	stateIdle = "idle"
	// watchUpgradeEvery is how often the updater's report is read for the start of an upgrade.
	watchUpgradeEvery = 2 * time.Second
)

// settings reads the policy. A missing file is the default, which is off. A file that does not
// parse gives the default too, with the error for the caller to show, so the policy is never off
// unseen.
func (u *Upgrades) settings() (UpgradeSettings, error) {
	s := defaultUpgradeSettings()
	raw, err := os.ReadFile(u.SettingsPath)
	if err != nil {
		return s, nil //nolint:nilerr // no file is a policy nobody has set
	}
	if err = json.Unmarshal(raw, &s); err != nil {
		return defaultUpgradeSettings(), fmt.Errorf("the saved upgrade settings cannot be read, so automatic upgrades are off until they are saved again: %w", err)
	}
	return s, nil
}

func defaultUpgradeSettings() UpgradeSettings {
	return UpgradeSettings{Policy: release.PolicyOff, Hour: defaultUpgradeHour, TimeZone: "UTC"}
}

// writeSettings replaces the policy file whole, so a crash never leaves half of it.
func (u *Upgrades) writeSettings(raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(u.SettingsPath), "."+filepath.Base(u.SettingsPath)+".*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", u.SettingsPath, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	err = tmp.Chmod(privateFile)
	if err == nil {
		_, err = tmp.Write(raw)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), u.SettingsPath)
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", u.SettingsPath, err)
	}
	return nil
}

// location is the settings' time zone, UTC when it no longer loads.
func (s UpgradeSettings) location() *time.Location {
	if loc, err := time.LoadLocation(s.TimeZone); err == nil && s.TimeZone != "" {
		return loc
	}
	return time.UTC
}

// index returns the verified release index, fetched again when the one at hand is maxAge old.
func (u *Upgrades) index(ctx context.Context, maxAge time.Duration) (*release.Index, string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cached != nil && u.Now().Sub(u.fetched) < maxAge {
		return u.cached, ""
	}
	ix, err := appliance.FetchIndex(ctx, u.HTTP, u.Index, u.Keys, u.Now())
	u.checked = u.Now()
	if err != nil {
		u.lastErr = err.Error()
		if u.cached != nil && !u.Now().Before(u.cached.Expires) {
			u.cached = nil
		}
		return u.cached, u.lastErr
	}
	u.cached, u.fetched, u.lastErr = ix, u.Now(), ""
	return ix, ""
}

type upgradesView struct {
	Version   string   `json:"version"`
	Available []string `json:"available"`
	Error     string   `json:"error,omitempty"`
	// Checked is when the releases were last looked for, whether that worked or not.
	Checked time.Time `json:"checked,omitzero"`
	// Steps are the parts of an upgrade in order, which status.step names one of.
	Steps    []string        `json:"steps"`
	Settings UpgradeSettings `json:"settings"`
	// SettingsError is why the saved settings could not be read, when they could not.
	SettingsError string                  `json:"settingsError,omitempty"`
	Status        *appliance.UpdateStatus `json:"status,omitempty"`
	// Management is whether the management cluster follows the appliance's upgrades on its own.
	Management *managementAutomatic `json:"management,omitempty"`
}

// aboutRelease keeps the updater's last result only while it speaks of the installed release: an
// upgrade from the shell (install.sh --upgrade) leaves the updater's record of an older one behind.
func aboutRelease(st *appliance.UpdateStatus, current string) *appliance.UpdateStatus {
	if st == nil {
		return nil
	}
	if st.State == "succeeded" && st.To == current || st.State != "succeeded" && st.From == current {
		return st
	}
	return nil
}

func (s *Server) upgradesStatus(w http.ResponseWriter, r *http.Request, u user) {
	up := s.Upgrades
	if up == nil {
		writeError(w, http.StatusNotFound, "Kubehenge upgrades itself only on the appliance, and this is not running on one.")
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	settings, settingsProblem := up.settings()
	settingsErr := ""
	if settingsProblem != nil {
		settingsErr = settingsProblem.Error()
	}
	v := upgradesView{
		Version: up.Current, Available: []string{}, Steps: appliance.UpdateSteps, Settings: settings, SettingsError: settingsErr, Status: aboutRelease(up.Spool.Status(), up.Current),
		Management: s.managementAutomatic(),
	}
	ix, errText := up.index(r.Context(), shownIndexAge)
	v.Error = errText
	up.mu.Lock()
	v.Checked = up.checked
	up.mu.Unlock()
	if cur, err := release.ParseVersion(up.Current); ix != nil && err == nil {
		var newer []release.SemVer
		for _, rel := range ix.Releases {
			if rv, parseErr := release.ParseVersion(rel.Version); parseErr == nil && cur.Less(rv) {
				newer = append(newer, rv)
			}
		}
		slices.SortFunc(newer, func(a, b release.SemVer) int {
			switch {
			case a.Less(b):
				return -1
			case b.Less(a):
				return 1
			default:
				return 0
			}
		})
		for _, rv := range newer {
			v.Available = append(v.Available, rv.String())
		}
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) upgrade(w http.ResponseWriter, r *http.Request, u user) {
	up := s.Upgrades
	if up == nil {
		writeError(w, http.StatusNotFound, "Kubehenge upgrades itself only on the appliance, and this is not running on one.")
		return
	}
	var req struct {
		Version string `json:"version"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	if s.applying() {
		writeError(w, http.StatusConflict, "the management cluster is being applied. Upgrade once it finishes")
		return
	}
	ix, errText := up.index(r.Context(), 0)
	if ix == nil {
		writeError(w, http.StatusBadGateway, "the release index: "+errText)
		return
	}
	if _, err := ix.Find(up.Current, req.Version); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	up.ask(req.Version)
	if err := up.Spool.Request(appliance.UpdateRequest{Version: req.Version}); err != nil {
		up.forgetAsk()
		s.Log.ErrorContext(r.Context(), "upgrade request", "error", err)
		writeError(w, http.StatusInternalServerError, "the upgrade could not start")
		return
	}
	s.Log.InfoContext(r.Context(), "appliance upgrade requested", "user", u.ticket.Username, "from", up.Current, "to", req.Version)
	// Everyone is signed out at once, the CLI's sessions too: the restart ends the interface's own,
	// and nothing may act on the appliance while it is replaced.
	s.sessions.endAll()
	clearSessionCookie(w)
	w.WriteHeader(http.StatusAccepted)
}

func (u *Upgrades) ask(version string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.asked, u.target = u.Now(), version
}

func (u *Upgrades) forgetAsk() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.asked, u.target = time.Time{}, ""
}

// upgradeStateView is what anyone is told of an upgrade: the release that runs and whether one is
// under way. It names no more than the sign-in page's own address does.
type upgradeStateView struct {
	Version string `json:"version"`
	// State is idle, updating or failed.
	State string `json:"state"`
	// To is the release being upgraded to, when known.
	To string `json:"to,omitempty"`
	// Step is the one of the updater's steps it is in, or failed in.
	Step string `json:"step,omitempty"`
	// Error is why a failed upgrade failed, and RolledBack tells that the release before was put back.
	Error      string `json:"error,omitempty"`
	RolledBack bool   `json:"rolledBack,omitempty"`
}

// state reads the updater's report. An upgrade this interface asked for counts as under way until
// the updater reports on it, as its last report is about an earlier one.
func (u *Upgrades) state() (upgradeStateView, bool) {
	v := upgradeStateView{Version: u.Current, State: stateIdle}
	st := aboutRelease(u.Spool.Status(), u.Current)
	u.mu.Lock()
	defer u.mu.Unlock()
	fresh := st != nil && (u.asked.IsZero() || !st.Time.Before(u.asked))
	waiting := !u.asked.IsZero() && !fresh && u.Now().Sub(u.asked) < askedFor
	v.To = u.target
	switch {
	case fresh && st.State == appliance.StateUpdating:
		v.State, v.Step = appliance.StateUpdating, st.Step
	case waiting:
		v.State = appliance.StateUpdating
	case fresh && st.State == appliance.StateFailed:
		v.State, v.Step, v.Error, v.RolledBack = appliance.StateFailed, st.Step, st.Error, st.RolledBack
	}
	running := v.State == appliance.StateUpdating
	started := running && !u.ended
	u.ended = running
	if v.State != appliance.StateUpdating {
		u.asked, u.target, v.To = time.Time{}, "", ""
	}
	return v, started
}

// upgradeState tells, to anyone, whether an upgrade is under way, for the page that waits for it.
func (s *Server) upgradeState(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.upgradeNow())
}

// upgradeNow reads the upgrade's state. Every session ends once the updater reports it is at work, an
// upgrade asked for by anyone or by the schedule alike. This is the one place that does it for
// those. watchUpgrade makes sure it is read even when no one asks.
func (s *Server) upgradeNow() upgradeStateView {
	if s.Upgrades == nil {
		return upgradeStateView{Version: release.Version, State: stateIdle}
	}
	v, started := s.Upgrades.state()
	if started {
		s.sessions.endAll()
	}
	return v
}

// upgrading tells whether an upgrade is under way, which no session may act during.
func (s *Server) upgrading() bool {
	return s.upgradeNow().State == appliance.StateUpdating
}

// watchUpgrade reads the upgrade's state until ctx ends, so that sessions end when a scheduled
// upgrade begins although nobody is looking.
func (s *Server) watchUpgrade(ctx context.Context) {
	if s.Upgrades == nil {
		return
	}
	t := time.NewTicker(watchUpgradeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.upgradeNow()
		}
	}
}

func (s *Server) upgradeSettings(w http.ResponseWriter, r *http.Request, u user) {
	up := s.Upgrades
	if up == nil {
		writeError(w, http.StatusNotFound, "Kubehenge upgrades itself only on the appliance, and this is not running on one.")
		return
	}
	var req UpgradeSettings
	if !readJSON(w, r, &req) {
		return
	}
	switch req.Policy {
	case release.PolicyOff, release.PolicyPatch, release.PolicyMinor:
	default:
		writeError(w, http.StatusUnprocessableEntity, "policy: off, patch or minor")
		return
	}
	if req.Hour < 0 || req.Hour > 23 {
		writeError(w, http.StatusUnprocessableEntity, "hour: 0 to 23")
		return
	}
	if req.TimeZone == "" {
		req.TimeZone = "UTC"
	}
	// Local names the appliance's clock, which is what the setting exists to avoid.
	if _, err := time.LoadLocation(req.TimeZone); err != nil || req.TimeZone == "Local" {
		writeError(w, http.StatusUnprocessableEntity, "timeZone: an IANA time zone, such as Europe/Berlin")
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	raw, err := json.Marshal(req)
	if err == nil {
		err = up.writeSettings(raw)
	}
	if err != nil {
		s.Log.ErrorContext(r.Context(), "upgrade settings", "error", err)
		writeError(w, http.StatusInternalServerError, "could not save the settings")
		return
	}
	s.Log.InfoContext(r.Context(), "appliance upgrade policy set", "user", u.ticket.Username, "policy", req.Policy, "hour", req.Hour, "timeZone", req.TimeZone)
	up.wake()
	writeJSON(w, http.StatusOK, req)
}

// wake tells autoUpgrade that what it waits for changed.
func (u *Upgrades) wake() {
	select {
	case u.changes() <- struct{}{}:
	default:
	}
}

// applying tells whether the management cluster is being applied or a template built, which a
// restart would cut off.
func (s *Server) applying() bool {
	return s.Appliance != nil && s.Appliance.Busy()
}

// autoUpgrade asks the updater, once a day at the chosen hour, for the newest release the policy
// allows. The updater decides whether there is one. Once the appliance runs a newer
// release than the one that applied the management cluster, it applies that too where an
// administrator switched that on, at once for each release, later tries in the hour. It sleeps until that hour, then looks once a minute within it, as
// an apply going on holds the upgrade back, and an upgrade of the appliance the apply. With both
// off it sleeps until the settings change.
func (s *Server) autoUpgrade(ctx context.Context) {
	up := s.Upgrades
	if up == nil {
		return
	}
	for {
		wait, on := up.untilHour(up.Now(), s.unattendedOn())
		if on && (wait == 0 || s.followPending()) {
			// The management cluster waits for an upgrade asked for now, which brings what it moves to.
			if !s.requestDueUpgrade() {
				s.applyDueManagement() //nolint:contextcheck // the run outlives the loop's wait on purpose, as one a request starts does
			}
			wait = time.Minute
		}
		var fire <-chan time.Time
		var t *time.Timer
		if on {
			t = time.NewTimer(wait)
			fire = t.C
		}
		select {
		case <-ctx.Done():
		case <-up.changes():
		case <-fire:
		}
		if t != nil {
			t.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// requestDueUpgrade asks the updater for an automatic upgrade when one is due, and tells whether it
// did.
func (s *Server) requestDueUpgrade() bool {
	req, ok := s.Upgrades.due(s.applying())
	if !ok {
		return false
	}
	if err := s.Upgrades.Spool.Request(req); err != nil {
		s.Log.Error("automatic upgrade request", "error", err)
		return false
	}
	s.Log.Info("automatic upgrade requested", "policy", req.Policy)
	return true
}

// followPending tells whether the upgrader owes the management cluster its first start for this
// release, which does not wait for the hour.
func (s *Server) followPending() bool {
	a := s.Appliance
	if a == nil || !s.unattendedOn() || a.Followed() == a.Release {
		return false
	}
	mu := s.managementUpgrade()
	return mu != nil && mu.Behind
}

// unattendedOn tells whether the management cluster follows the appliance's upgrades on its own.
func (s *Server) unattendedOn() bool {
	return s.Appliance != nil && s.Appliance.UnattendedOn() != nil
}

// untilHour is how long until the chosen hour starts, 0 within it. Not on while the policy is off,
// unless the management cluster's automatic upgrades are on (management).
func (u *Upgrades) untilHour(now time.Time, management bool) (time.Duration, bool) { //nolint:revive // flag-parameter: management is a state the decision reads, not a mode
	st, _ := u.settings() // an unreadable file is shown by upgradesStatus, and acts as off here
	if st.Policy == release.PolicyOff && !management {
		return 0, false
	}
	loc := st.location()
	t := now.In(loc)
	start := time.Date(t.Year(), t.Month(), t.Day(), st.Hour, 0, 0, 0, loc)
	switch {
	case t.Before(start):
		return start.Sub(t), true
	case t.Before(start.Add(time.Hour)):
		return 0, true
	}
	return time.Date(t.Year(), t.Month(), t.Day()+1, st.Hour, 0, 0, 0, loc).Sub(t), true
}

// changes tells autoUpgrade that the settings changed.
func (u *Upgrades) changes() chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.changed == nil {
		u.changed = make(chan struct{}, 1)
	}
	return u.changed
}

// due returns the automatic request to make now, if any: in the chosen hour, once a day, never
// during an apply.
func (u *Upgrades) due(applying bool) (appliance.UpdateRequest, bool) { //nolint:revive // flag-parameter: applying is the state the decision reads, not a mode
	st, _ := u.settings() // an unreadable file is shown by upgradesStatus, and acts as off here
	now := u.Now().In(st.location())
	u.mu.Lock()
	defer u.mu.Unlock()
	// Kept on disk, since an upgrade restarts the interface within the same hour.
	if u.lastRun.IsZero() {
		if raw, err := os.ReadFile(u.SettingsPath + ".last"); err == nil {
			_ = u.lastRun.UnmarshalText(raw)
		}
	}
	if st.Policy == release.PolicyOff || applying || now.Hour() != st.Hour || now.Sub(u.lastRun) < oncePerDay {
		return appliance.UpdateRequest{}, false
	}
	u.lastRun = now
	if raw, err := now.MarshalText(); err == nil {
		_ = os.WriteFile(u.SettingsPath+".last", raw, privateFile)
	}
	return appliance.UpdateRequest{Policy: st.Policy}, true
}

// managementPath records when an automatic apply of the management cluster last started, kept on
// disk so that a restart within the hour does not run it again.
func (u *Upgrades) managementPath() string { return u.SettingsPath + ".management" }

// managementDue tells whether an automatic apply of the management cluster may start now: in the
// chosen hour, once a day, never beside another job.
func (u *Upgrades) managementDue(applying bool) bool {
	st, _ := u.settings() // an unreadable file is shown by upgradesStatus, and acts as off here
	now := u.Now().In(st.location())
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.lastManagement.IsZero() {
		if raw, err := os.ReadFile(u.managementPath()); err == nil {
			_ = u.lastManagement.UnmarshalText(raw)
		}
	}
	return !applying && now.Hour() == st.Hour && now.Sub(u.lastManagement) >= oncePerDay
}

// managementStarted records that an automatic apply of the management cluster started, or failed
// to, so that the next is tried the next day.
func (u *Upgrades) managementStarted() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.lastManagement = u.Now()
	if raw, err := u.lastManagement.MarshalText(); err == nil {
		_ = os.WriteFile(u.managementPath(), raw, privateFile)
	}
}
