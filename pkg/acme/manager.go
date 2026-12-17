package acme

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const SourceACME = "acme"

const (
	retryFirst  = time.Minute
	retryCap    = time.Hour
	giveUpAfter = 24 * time.Hour
	retryLate   = 24 * time.Hour
	// RFC 9773 recommends asking for renewal information again about every six hours.
	ariEvery     = 6 * time.Hour
	orderTimeout = 30 * time.Minute
)

type Served struct {
	Leaf   *x509.Certificate
	Source string
	Order  string
}

type Manager struct {
	Name          func() string
	HTTPListening bool
	Log           *slog.Logger
	Roots         *x509.CertPool
	Transport     func() (*http.Transport, error)
	Served        func() Served
	Deliver       func(ctx context.Context, in *Issued) error
	Now           func() time.Time
	After         func(time.Duration) <-chan time.Time
	Obtain        func(ctx context.Context, set *Setting, name string, replaces *x509.Certificate) (certPEM, keyPEM []byte, err error)
	ARI           func(ctx context.Context, set *Setting, leaf *x509.Certificate) (time.Time, error)
	NewProvider   ProviderFunc

	store      store
	challenges challenges
	mu         sync.Mutex
	cancel     context.CancelFunc
	ordering   bool
	wake       chan struct{}
	unsaved    int
	heldUntil  time.Time
}

func New(dir string) *Manager {
	m := &Manager{Now: time.Now, After: time.After, wake: make(chan struct{}, 1)}
	if dir == "" {
		m.store = &memoryStore{}
		return m
	}
	ds := dirStore{dir: dir}
	ds.leftovers()
	m.store = ds
	return m
}

func (m *Manager) Save(req *Request) (*View, error) {
	name := m.PublicName()
	if name == "" {
		return nil, NoPublicName()
	}
	if bad := CheckName(name); bad != nil {
		return nil, bad
	}
	if req.Proof == ProofHTTP && !m.HTTPListening {
		return nil, refuse(CodeNoHTTP, "The %s proof needs port 80, where this interface does not listen. Choose another proof", ProofHTTP)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, _, err := m.load()
	if err != nil {
		return nil, err
	}
	set, bad := build(req, old)
	if bad != nil {
		return nil, bad
	}
	if set.Proof == ProofDNS {
		if bad = m.checkProvider(set); bad != nil {
			return nil, bad
		}
	}
	set.Generation = newID()
	raw, err := set.marshal()
	if err != nil {
		return nil, err
	}
	if acct, ok := m.readAccount(); ok && (acct.Directory != set.Directory || (old != nil && (old.Email != set.Email || old.KeyID != set.KeyID || old.HMACKey != set.HMACKey))) {
		if err = m.store.remove(accountFile); err != nil {
			return nil, err
		}
	}
	if err = m.store.write(settingFile, raw); err != nil {
		return nil, err
	}
	st := &State{Want: set.Generation}
	if err = m.saveState(st); err != nil {
		return nil, err
	}
	m.stopOrderLocked()
	m.poke()
	return m.viewLocked(set, st), nil
}

func NoPublicName() *RefusalError {
	return refuse(CodeNoPublicName, "ACME needs a DNS name as the public address. Change the address to one")
}

func (m *Manager) OrderNow() (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	set, st, err := m.load()
	if err != nil {
		return nil, err
	}
	if set == nil {
		return nil, refuse(CodeNotSet, "ACME is not set. Save a setting first")
	}
	if m.ordering {
		return nil, refuse(CodeOrdering, "An order is already under way. Wait for it to end")
	}
	*st = State{Want: newID(), Delivered: st.Delivered, LastSuccess: st.LastSuccess, RenewalFor: st.RenewalFor, NextRenewal: st.NextRenewal, ARIChecked: st.ARIChecked}
	if err = m.saveState(st); err != nil {
		return nil, err
	}
	m.poke()
	return m.viewLocked(set, st), nil
}

type Snapshot struct {
	m     *Manager
	files map[string][]byte
}

func (m *Manager) Disable() *Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := &Snapshot{m: m, files: map[string][]byte{}}
	for _, name := range files {
		if raw, err := m.store.read(name); err == nil {
			snap.files[name] = raw
		}
		if err := m.store.remove(name); err != nil {
			m.log().Error("removing the ACME setting", "file", name, "error", err)
		}
	}
	m.stopOrderLocked()
	return snap
}

func (s *Snapshot) Restore() {
	if s == nil || len(s.files) == 0 {
		return
	}
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	for name, raw := range s.files {
		if err := s.m.store.write(name, raw); err != nil {
			s.m.log().Error("restoring the ACME setting", "file", name, "error", err)
		}
	}
	s.m.poke()
}

func (m *Manager) Current(generation string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	set, _, err := m.load()
	return err == nil && set != nil && set.Generation == generation
}

func CheckName(name string) *RefusalError {
	if strings.Contains(name, ".") {
		return nil
	}
	return refuse(CodeNoPublicName, "ACME needs a name with a dot, such as kubehenge.example.org, not %q. Change the address", name)
}

func (m *Manager) PublicName() string {
	if m.Name == nil {
		return ""
	}
	name := m.Name()
	if _, err := netip.ParseAddr(name); err == nil {
		return ""
	}
	return name
}

func Providers() []string {
	names := providerNames()
	slices.Sort(names)
	return names
}

func fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}

func (m *Manager) Run(ctx context.Context) {
	for ctx.Err() == nil {
		due, recheck, ok := m.decide(ctx)
		if ok && !due.After(m.now()) {
			m.order(ctx)
			continue
		}
		var timer <-chan time.Time
		if ok {
			if !recheck.IsZero() && recheck.Before(due) {
				due = recheck
			}
			timer = m.After(due.Sub(m.now()))
		}
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-timer:
		}
	}
}

func (m *Manager) View() *View {
	m.mu.Lock()
	defer m.mu.Unlock()
	set, st, err := m.load()
	if err != nil || set == nil {
		return nil
	}
	return m.viewLocked(set, st)
}

func (m *Manager) Failed() (string, bool) {
	v := m.View()
	if v == nil || !v.GivenUp {
		return "", false
	}
	return strings.TrimSpace(v.Error), true
}

func (m *Manager) decide(ctx context.Context) (time.Time, time.Time, bool) {
	m.mu.Lock()
	set, st, err := m.load()
	if err != nil {
		m.mu.Unlock()
		m.log().Error("reading the ACME setting", "error", err)
		return time.Time{}, time.Time{}, false
	}
	if set == nil {
		m.mu.Unlock()
		return time.Time{}, time.Time{}, false
	}
	served := m.served()
	if st.Delivered && served.Source != SourceACME && served.Leaf != nil {
		m.mu.Unlock()
		m.Disable()
		return time.Time{}, time.Time{}, false
	}
	if st.Want != "" && served.Source == SourceACME && served.Order == st.Want {
		st.Want, st.Delivered = "", true
		_ = m.saveState(st)
	}
	now := m.now()
	due, askARI := dueAt(st, served, now)
	var recheck time.Time
	if st.NextAttempt.IsZero() && st.Want == "" && served.Leaf != nil && served.Source == SourceACME && !st.ARIChecked.IsZero() {
		recheck = st.ARIChecked.Add(ariEvery)
	}
	if m.heldUntil.After(now) {
		askARI, recheck = false, m.heldUntil
		if due.Before(m.heldUntil) {
			due = m.heldUntil
		}
	}
	m.mu.Unlock()
	if askARI && due.After(now) {
		m.askARI(ctx, set, served.Leaf)
		return m.decide(ctx)
	}
	return due, recheck, true
}

func (m *Manager) served() Served {
	if m.Served == nil {
		return Served{}
	}
	return m.Served()
}

func dueAt(st *State, served Served, now time.Time) (time.Time, bool) {
	if !st.NextAttempt.IsZero() {
		return st.NextAttempt, false
	}
	if st.Want != "" || served.Leaf == nil || served.Source != SourceACME {
		return now, false
	}
	leaf := served.Leaf
	due := thirdLeft(leaf)
	if st.RenewalFor == fingerprint(leaf) && !st.NextRenewal.IsZero() {
		due = st.NextRenewal
	}
	return due, st.ARIChecked.IsZero() || now.Sub(st.ARIChecked) >= ariEvery || st.RenewalFor != fingerprint(leaf)
}

func (m *Manager) askARI(ctx context.Context, set *Setting, leaf *x509.Certificate) {
	var at time.Time
	var err error
	if m.ARI != nil {
		at, err = m.ARI(ctx, set, leaf)
	} else {
		at, err = m.legoARI(ctx, set, leaf)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, st, loadErr := m.load()
	if loadErr != nil || cur == nil || cur.Generation != set.Generation {
		return
	}
	st.ARIChecked = m.now()
	st.RenewalFor = fingerprint(leaf)
	if err == nil {
		st.NextRenewal = at
	} else {
		st.NextRenewal = time.Time{}
	}
	if err = m.saveState(st); err != nil {
		m.log().Error("keeping the ACME progress", "error", err)
	}
}

func (m *Manager) order(ctx context.Context) {
	m.mu.Lock()
	set, st, err := m.load()
	if err != nil || set == nil || m.ordering {
		m.mu.Unlock()
		return
	}
	served := m.served()
	id := st.Want
	if id == "" {
		id = newID()
		st.Want = id
		if err = m.saveState(st); err != nil {
			m.log().Error("keeping the ACME progress", "error", err)
		}
	}
	orderCtx, cancel := context.WithTimeout(ctx, orderTimeout)
	m.cancel, m.ordering = cancel, true
	m.mu.Unlock()
	defer cancel()

	err = m.obtainAndDeliver(orderCtx, set, id, served.Leaf)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancel, m.ordering = nil, false
	cur, st, loadErr := m.load()
	if loadErr != nil || cur == nil || cur.Generation != set.Generation {
		return
	}
	if ctx.Err() != nil || (errors.Is(err, context.Canceled) && orderCtx.Err() != nil) {
		return
	}
	if err != nil {
		m.fail(set, st, err)
		return
	}
	now := m.now()
	*st = State{Delivered: true, LastSuccess: now}
	if err = m.saveState(st); err != nil {
		m.log().Error("keeping the ACME progress", "error", err)
	}
	m.log().Info("the interface's certificate was issued by ACME", "directory", set.Directory)
}

func (m *Manager) obtainAndDeliver(ctx context.Context, set *Setting, id string, replaces *x509.Certificate) error {
	name := m.PublicName()
	if name == "" {
		return errors.New("the appliance has no public DNS name")
	}
	obtain := m.Obtain
	if obtain == nil {
		obtain = m.legoObtain
	}
	cert, key, err := obtain(ctx, set, name, replaces)
	if err != nil {
		return err
	}
	return m.Deliver(ctx, &Issued{Generation: set.Generation, OrderID: id, CertPEM: cert, KeyPEM: key})
}

func sentence(s string) string {
	first, _, _ := strings.Cut(s, " ")
	if first == "" || strings.ContainsAny(first, `./\`) {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func (m *Manager) fail(set *Setting, st *State, err error) {
	now := m.now()
	st.Error, st.ErrorAt = sentence(set.scrub(err.Error())), now
	if st.FailingSince.IsZero() {
		st.FailingSince = now
	}
	st.Attempts++
	if now.Sub(st.FailingSince) >= giveUpAfter {
		st.GivenUp, st.NextAttempt = true, now.Add(retryLate)
		m.log().Error("the interface's certificate from ACME has failed for a day, trying once a day. Save the setting again or order again once the cause is fixed",
			"directory", set.Directory, "error", st.Error)
	} else {
		st.NextAttempt = now.Add(backoff(st.Attempts))
		m.log().Warn("an ACME order failed", "directory", set.Directory, "error", st.Error, "retry", st.NextAttempt.UTC().Format(time.RFC3339))
	}
	if err = m.saveState(st); err != nil {
		m.log().Error("keeping the ACME progress", "error", err)
	}
}

func backoff(attempts int) time.Duration {
	d := retryFirst
	for range attempts - 1 {
		if d >= retryCap {
			break
		}
		d *= 2
	}
	return min(d, retryCap)
}

type View struct {
	Directory              string       `json:"directory"`
	Email                  string       `json:"email,omitempty"`
	Proof                  string       `json:"proof"`
	Profile                string       `json:"profile,omitempty"`
	ExternalAccountBinding *BindingView `json:"externalAccountBinding,omitempty"`
	DirectoryCASet         bool         `json:"directoryCASet"`
	DNSProvider            string       `json:"dnsProvider,omitempty"`
	DNSCredentialsSet      []string     `json:"dnsCredentialsSet"`
	Resolvers              []string     `json:"resolvers"`
	State                  string       `json:"state"`
	GivenUp                bool         `json:"givenUp"`
	Error                  string       `json:"error,omitempty"`
	ErrorAt                *time.Time   `json:"errorAt,omitempty"`
	NextAttempt            *time.Time   `json:"nextAttempt,omitempty"`
	LastSuccess            *time.Time   `json:"lastSuccess,omitempty"`
	NextRenewal            *time.Time   `json:"nextRenewal,omitempty"`
	PublicName             string       `json:"publicName,omitempty"`
}

type BindingView struct {
	KeyID      string `json:"keyID"`
	HMACKeySet bool   `json:"hmacKeySet"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func (m *Manager) viewLocked(set *Setting, st *State) *View {
	v := &View{
		Directory: set.Directory, Email: set.Email, Proof: set.Proof, Profile: set.Profile, DirectoryCASet: set.DirectoryCA != "",
		DNSProvider: set.DNSProvider, DNSCredentialsSet: []string{}, Resolvers: append([]string{}, set.Resolvers...), GivenUp: st.GivenUp,
		Error: st.Error, ErrorAt: timePtr(st.ErrorAt), NextAttempt: timePtr(st.NextAttempt), LastSuccess: timePtr(st.LastSuccess),
		PublicName: m.PublicName(),
	}
	if v.Resolvers == nil {
		v.Resolvers = []string{}
	}
	if set.KeyID != "" {
		v.ExternalAccountBinding = &BindingView{KeyID: set.KeyID, HMACKeySet: set.HMACKey != ""}
	}
	for name, value := range set.DNSCredentials {
		if value != "" {
			v.DNSCredentialsSet = append(v.DNSCredentialsSet, name)
		}
	}
	slices.Sort(v.DNSCredentialsSet)
	served := m.served()
	if served.Leaf != nil && served.Source == SourceACME && st.RenewalFor == fingerprint(served.Leaf) {
		v.NextRenewal = timePtr(st.NextRenewal)
	}
	if v.NextRenewal == nil && served.Leaf != nil && served.Source == SourceACME && st.Want == "" {
		v.NextRenewal = timePtr(thirdLeft(served.Leaf))
	}
	switch {
	case m.ordering || (st.Want != "" && st.Error == "" && !st.GivenUp):
		v.State = "ordering"
	case st.Error != "":
		v.State = "failing"
	default:
		v.State = "issued"
	}
	return v
}

func (m *Manager) log() *slog.Logger {
	if m.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return m.Log
}

func (m *Manager) now() time.Time { return m.Now() }

func (m *Manager) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) load() (*Setting, *State, error) {
	raw, err := m.store.read(settingFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var set Setting
	if err = json.Unmarshal(raw, &set); err != nil {
		return nil, nil, fmt.Errorf("reading the ACME setting: %w", err)
	}
	st := &State{}
	switch raw, err = m.store.read(StateFile); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, nil, err
	default:
		if err = json.Unmarshal(raw, st); err != nil {
			return nil, nil, fmt.Errorf("reading the ACME progress: %w", err)
		}
	}
	return &set, st, nil
}

func (m *Manager) saveState(st *State) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encoding the ACME progress: %w", err)
	}
	if err = m.store.write(StateFile, raw); err != nil {
		m.unsaved++
		m.heldUntil = m.now().Add(backoff(m.unsaved))
		return err
	}
	m.unsaved, m.heldUntil = 0, time.Time{}
	return nil
}

func (m *Manager) stopOrderLocked() {
	if m.cancel != nil {
		m.cancel()
	}
}

func (m *Manager) newProvider() ProviderFunc {
	if m.NewProvider != nil {
		return m.NewProvider
	}
	return legoProvider
}

func (m *Manager) checkProvider(set *Setting) *RefusalError {
	_, err := m.newProvider()(set.DNSProvider, set.DNSCredentials)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnknownProvider):
		return refuse(CodeDNSProvider, "No DNS provider is called %q. Choose one from the list of providers", set.DNSProvider)
	}
	if missing := missingVariables(err.Error()); missing != "" {
		return refuse(CodeDNSCredential, "The DNS provider %s needs %s. Add them as variables", set.DNSProvider, missing)
	}
	return refuse(CodeDNSCredential, "The DNS provider %s refuses its credentials: %s. Check each variable it reads", set.DNSProvider, set.scrub(err.Error()))
}

func missingVariables(msg string) string {
	const marker = "some credentials information are missing: "
	parts := strings.Split(msg, marker)
	var sets []string
	for _, part := range parts[1:] {
		list, _, _ := strings.Cut(part, " ")
		if list = strings.TrimSpace(list); list == "" {
			continue
		}
		names := strings.Split(list, ",")
		last := len(names) - 1
		set := names[last]
		if last > 0 {
			set = strings.Join(names[:last], ", ") + " and " + set
		}
		sets = append(sets, set)
	}
	return strings.Join(sets, ", or ")
}

const idBytes = 12

func newID() string {
	b := make([]byte, idBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func thirdLeft(leaf *x509.Certificate) time.Time {
	return leaf.NotAfter.Add(-leaf.NotAfter.Sub(leaf.NotBefore) / 3) //nolint:mnd // a third of the lifetime
}
