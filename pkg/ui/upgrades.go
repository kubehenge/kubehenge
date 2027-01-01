package ui

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/release"
)

type Upgrades struct {
	Spool        appliance.Spool
	Index        string
	HTTP         *http.Client
	SettingsPath string
	Now          func() time.Time
	Current      string
	Keys         []ed25519.PublicKey

	SiteZone func() string

	mu        sync.Mutex
	saving    sync.Mutex
	cached    *release.Index
	fetched   time.Time
	failed    time.Time
	lastErr   string
	fetching  chan struct{}
	shownWait time.Duration
	checked   time.Time
	lastRun   time.Time
	changed   chan struct{}

	lastManagement time.Time

	asked  time.Time
	target string
}

type UpgradeSettings struct {
	Policy   release.Policy `json:"policy"`
	Hour     int            `json:"hour"`
	TimeZone string         `json:"timeZone"`
}

const (
	defaultUpgradeHour = 3
	shownIndexAge      = time.Minute
	failedIndexAge     = 5 * time.Second
	shownIndexWait     = 3 * time.Second
	oncePerDay         = 20 * time.Hour
	askedFor           = 2 * time.Minute
	stateIdle          = "idle"
)

func (u *Upgrades) settings() (UpgradeSettings, error) {
	s := defaultUpgradeSettings()
	if u.SiteZone != nil {
		s.TimeZone = u.SiteZone()
	}
	raw, err := os.ReadFile(u.SettingsPath)
	if err != nil {
		return s, nil //nolint:nilerr // no file is a policy nobody has set
	}
	if err = json.Unmarshal(raw, &s); err != nil {
		off := defaultUpgradeSettings()
		off.Policy = release.PolicyOff
		return off, fmt.Errorf("the saved upgrade settings cannot be read, so automatic upgrades are off until they are saved again: %w", err)
	}
	if s.Policy == "minor" {
		s.Policy = release.PolicyPatch
	}
	return s, nil
}

func defaultUpgradeSettings() UpgradeSettings {
	return UpgradeSettings{Policy: release.PolicyKeepMachines, Hour: defaultUpgradeHour, TimeZone: "UTC"}
}

func (s UpgradeSettings) location() *time.Location {
	if loc, err := time.LoadLocation(s.TimeZone); err == nil && s.TimeZone != "" {
		return loc
	}
	return time.UTC
}

func (u *Upgrades) index(ctx context.Context, maxAge time.Duration) (*release.Index, string) {
	ctx = context.WithoutCancel(ctx)
	if maxAge == 0 {
		u.fetch(ctx)
	} else if done := u.refresh(ctx, maxAge); done != nil {
		select {
		case <-done:
		case <-time.After(cmp.Or(u.shownWait, shownIndexWait)):
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.cached, u.lastErr
}

func (u *Upgrades) refresh(ctx context.Context, maxAge time.Duration) <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.Now()
	if u.lastErr == "" && u.cached != nil && now.Sub(u.fetched) < maxAge ||
		u.lastErr != "" && now.Sub(u.failed) < failedIndexAge {
		return nil
	}
	if u.fetching == nil {
		done := make(chan struct{})
		u.fetching = done
		go func() {
			u.fetch(ctx)
			u.mu.Lock()
			defer u.mu.Unlock()
			u.fetching = nil
			close(done)
		}()
	}
	return u.fetching
}

func (u *Upgrades) fetch(ctx context.Context) {
	ix, err := appliance.FetchIndex(ctx, u.HTTP, u.Index, u.Keys)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.checked = u.Now()
	if err != nil {
		u.failed, u.lastErr = u.checked, err.Error()
		return
	}
	u.cached, u.fetched, u.lastErr = ix, u.checked, ""
}

func (u *Upgrades) held(ix *release.Index, st UpgradeSettings) string {
	if st.Policy != release.PolicyKeepMachines {
		return ""
	}
	if r := ix.Held(u.Current); r != nil {
		return r.Version
	}
	return ""
}

type upgradesView struct {
	Appliance     bool                    `json:"appliance"`
	Version       string                  `json:"version"`
	Available     []string                `json:"available"`
	Error         string                  `json:"error,omitempty"`
	Checking      bool                    `json:"checking,omitempty"`
	Warning       string                  `json:"warning,omitempty"`
	Checked       time.Time               `json:"checked,omitzero"`
	Steps         []string                `json:"steps"`
	Settings      UpgradeSettings         `json:"settings"`
	SettingsStamp string                  `json:"settingsStamp"`
	SettingsError string                  `json:"settingsError,omitempty"`
	Status        *appliance.UpdateStatus `json:"status,omitempty"`
	Rebuilds      string                  `json:"rebuilds,omitempty"`
	Management    *managementAutomatic    `json:"management,omitempty"`
}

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
		writeJSON(w, http.StatusOK, upgradesView{Available: []string{}, Steps: []string{}})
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
		Appliance: true, Version: up.Current, Available: []string{}, Steps: appliance.UpdateSteps, Settings: settings, SettingsStamp: appliance.Stamp(settings), SettingsError: settingsErr, Status: aboutRelease(up.Spool.Status(), up.Current),
		Management: s.managementAutomatic(r.Context()),
	}
	ix, errText := up.index(r.Context(), shownIndexAge)
	v.Error = errText
	v.Checking = ix == nil && errText == ""
	if ix != nil {
		v.Warning = ix.Warning(up.Now())
		v.Rebuilds = up.held(ix, settings)
	}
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

func (s *Server) upgradable(w http.ResponseWriter, r *http.Request, u user, version string) (*Upgrades, bool) {
	up := s.Upgrades
	if up == nil {
		writeError(w, http.StatusNotFound, noUpgrades)
		return nil, false
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return nil, false
	}
	if s.applying() {
		writeError(w, http.StatusConflict, "the management cluster is being applied. Upgrade once it finishes")
		return nil, false
	}
	ix, errText := up.index(r.Context(), 0)
	if ix == nil {
		writeError(w, http.StatusBadGateway, "the release index: "+errText)
		return nil, false
	}
	if _, err := ix.Find(up.Current, version); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return nil, false
	}
	return up, true
}

const noUpgrades = "Kubehenge upgrades itself only on the appliance."

func (s *Server) upgrade(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Version string `json:"version"`
	}
	if s.Upgrades != nil && !readJSON(w, r, &req) {
		return
	}
	up, ok := s.upgradable(w, r, u, req.Version)
	if !ok {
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

type upgradeStateView struct {
	Version    string `json:"version"`
	State      string `json:"state"`
	To         string `json:"to,omitempty"`
	Step       string `json:"step,omitempty"`
	Error      string `json:"error,omitempty"`
	RolledBack bool   `json:"rolledBack,omitempty"`
}

func (u *Upgrades) state() upgradeStateView {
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
	if v.State != appliance.StateUpdating {
		u.asked, u.target, v.To = time.Time{}, "", ""
	}
	return v
}

func (s *Server) upgradeState(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.upgradeNow())
}

func (s *Server) upgradeNow() upgradeStateView {
	if s.Upgrades == nil {
		return upgradeStateView{Version: release.Version, State: stateIdle}
	}
	return s.Upgrades.state()
}

func (s *Server) upgrading() bool {
	return s.upgradeNow().State == appliance.StateUpdating
}

func (s *Server) upgradeSettingsAllowed(w http.ResponseWriter, r *http.Request, u user, req *UpgradeSettings) bool {
	if s.Upgrades == nil {
		writeError(w, http.StatusNotFound, noUpgrades)
		return false
	}
	switch req.Policy {
	case release.PolicyOff, release.PolicyKeepMachines, release.PolicyPatch:
	default:
		writeError(w, http.StatusUnprocessableEntity, "policy: off, keep-machines or patch")
		return false
	}
	if req.Hour < 0 || req.Hour > 23 {
		writeError(w, http.StatusUnprocessableEntity, "hour: 0 to 23")
		return false
	}
	if req.TimeZone == "" {
		req.TimeZone = "UTC"
	}
	if _, err := time.LoadLocation(req.TimeZone); err != nil || req.TimeZone == "Local" {
		writeError(w, http.StatusUnprocessableEntity, "timeZone: an IANA time zone, such as Europe/Berlin")
		return false
	}
	return s.require(w, r, u, "/", setupPrivileges...)
}

func (s *Server) upgradeSettings(w http.ResponseWriter, r *http.Request, u user) {
	up := s.Upgrades
	var req UpgradeSettings
	if up != nil && !readJSON(w, r, &req) {
		return
	}
	if !s.upgradeSettingsAllowed(w, r, u, &req) {
		return
	}
	up.saving.Lock()
	defer up.saving.Unlock()
	was, _ := up.settings()
	if changedSince(w, r, appliance.Stamp(was), "the upgrade settings changed meanwhile. Reload and try again") {
		return
	}
	raw, err := json.Marshal(req)
	if err == nil {
		err = appliance.WriteFileAtomic(up.SettingsPath, raw)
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

func (u *Upgrades) wake() {
	select {
	case u.changes() <- struct{}{}:
	default:
	}
}

func (s *Server) applying() bool {
	return s.Appliance != nil && s.Appliance.Busy()
}

func (s *Server) autoUpgrade(ctx context.Context) {
	up := s.Upgrades
	if up == nil {
		return
	}
	for {
		wait, on := up.untilHour(up.Now(), s.unattendedOn())
		if on && (wait == 0 || s.followPending()) {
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

func (s *Server) followPending() bool {
	a := s.Appliance
	if a == nil || a.Followed() == a.Release {
		return false
	}
	if kept := a.UnattendedOn(); kept == nil || kept.KeyLost {
		return false
	}
	mu := s.managementUpgrade()
	return mu != nil && mu.Behind
}

func (s *Server) unattendedOn() bool {
	return s.Appliance != nil && s.Appliance.UnattendedOn() != nil
}

func (u *Upgrades) untilHour(now time.Time, management bool) (time.Duration, bool) { //nolint:revive // flag-parameter: management is a state the decision reads, not a mode
	st, _ := u.settings()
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

func (u *Upgrades) changes() chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.changed == nil {
		u.changed = make(chan struct{}, 1)
	}
	return u.changed
}

func (u *Upgrades) due(applying bool) (appliance.UpdateRequest, bool) { //nolint:revive // flag-parameter: applying is the state the decision reads, not a mode
	st, _ := u.settings()
	now := u.Now().In(st.location())
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.lastRun.IsZero() {
		if raw, err := os.ReadFile(u.SettingsPath + ".last"); err == nil {
			_ = u.lastRun.UnmarshalText(raw)
		}
	}
	if st.Policy == release.PolicyOff || applying || now.Hour() != st.Hour || ranToday(now, u.lastRun) {
		return appliance.UpdateRequest{}, false
	}
	u.lastRun = now
	if raw, err := now.MarshalText(); err == nil {
		_ = appliance.WriteFileAtomic(u.SettingsPath+".last", raw)
	}
	return appliance.UpdateRequest{Policy: st.Policy}, true
}

func (u *Upgrades) managementPath() string { return u.SettingsPath + ".management" }

func (u *Upgrades) managementDue(applying bool) bool {
	st, _ := u.settings()
	now := u.Now().In(st.location())
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.lastManagement.IsZero() {
		if raw, err := os.ReadFile(u.managementPath()); err == nil {
			_ = u.lastManagement.UnmarshalText(raw)
		}
	}
	return !applying && now.Hour() == st.Hour && !ranToday(now, u.lastManagement)
}

func ranToday(now, last time.Time) bool {
	since := now.Sub(last)
	return since >= 0 && since < oncePerDay
}

func (u *Upgrades) managementStarted() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.lastManagement = u.Now()
	if raw, err := u.lastManagement.MarshalText(); err == nil {
		_ = appliance.WriteFileAtomic(u.managementPath(), raw)
	}
}
