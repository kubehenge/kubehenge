package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const sessionCookie = "__Host-kubehenge-session"

const (
	challengeLifetime = 5 * time.Minute
	renewAfter        = pve.TicketLifetime / 2
	renewUnusedAfter  = 15 * time.Minute
	renewalsAtOnce    = 8
	renewalTimeout    = 10 * time.Second
)

type session struct {
	id      string
	csrf    string
	created time.Time
	cli     bool

	mu        sync.Mutex
	used      time.Time
	ticket    *pve.Ticket
	challenge *pve.Challenge
	renewing  bool
}

type sessions struct {
	accounts  Accounts
	maxAge    time.Duration
	cliMaxAge time.Duration
	idle      time.Duration
	now       func() time.Time
	store     sessionStore
	log       *slog.Logger

	saving  sync.Mutex
	unsaved atomic.Bool
	mu      sync.Mutex
	byID    map[string]*session
}

type sessionStore interface {
	KeepSessions(plain []byte) error
	KeptSessions() ([]byte, error)
}

type keptSession struct {
	ID         string    `json:"id"`
	CSRF       string    `json:"csrf"`
	Created    time.Time `json:"created"`
	Used       time.Time `json:"used"`
	Browser    bool      `json:"browser,omitempty"`
	User       string    `json:"user"`
	Ticket     string    `json:"ticket,omitempty"`
	TicketCSRF string    `json:"ticketCsrf,omitempty"`
	Token      string    `json:"token,omitempty"`
	Issued     time.Time `json:"issued"`
}

func newSessions(accounts Accounts, maxAge, cliMaxAge time.Duration, store sessionStore, log *slog.Logger) *sessions {
	if cliMaxAge == 0 {
		cliMaxAge = maxAge
	}
	s := &sessions{accounts: accounts, maxAge: maxAge, cliMaxAge: cliMaxAge, now: time.Now, store: store, log: log, byID: map[string]*session{}}
	s.load()
	return s
}

func (s *sessions) load() {
	if s.store == nil {
		return
	}
	raw, err := s.store.KeptSessions()
	var kept []keptSession
	if err == nil && raw != nil {
		err = json.Unmarshal(raw, &kept)
	}
	if err != nil {
		s.log.Warn("the kept sessions are discarded", "error", err)
		s.save()
		return
	}
	for i := range kept {
		k := &kept[i]
		ticket := &pve.Ticket{Username: k.User, Ticket: k.Ticket, CSRF: k.TicketCSRF, Token: k.Token, Issued: k.Issued}
		s.byID[k.ID] = &session{id: k.ID, csrf: k.CSRF, created: k.Created, used: k.Used, cli: !k.Browser, ticket: ticket}
	}
}

func (s *sessions) save() {
	if s.store == nil {
		return
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	all := slices.Collect(maps.Values(s.byID))
	s.mu.Unlock()
	kept := []keptSession{}
	for _, sess := range all {
		sess.mu.Lock()
		if sess.ticket != nil {
			t := sess.ticket
			kept = append(kept, keptSession{
				ID: sess.id, CSRF: sess.csrf, Created: sess.created, Used: sess.used, Browser: !sess.cli,
				User: t.Username, Ticket: t.Ticket, TicketCSRF: t.CSRF, Token: t.Token, Issued: t.Issued,
			})
		}
		sess.mu.Unlock()
	}
	raw, err := json.Marshal(kept)
	if err == nil {
		err = s.store.KeepSessions(raw)
	}
	s.unsaved.Store(err != nil)
	if err != nil {
		s.log.Error("keeping the sessions", "error", err)
	}
}

const tokenBytes = 32

func randomToken() string {
	b := make([]byte, tokenBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *sessions) start(w http.ResponseWriter, ticket *pve.Ticket, challenge *pve.Challenge, cli bool) *session {
	now := s.now()
	sess := &session{id: randomToken(), csrf: randomToken(), created: now, used: now, cli: cli, ticket: ticket, challenge: challenge}
	s.mu.Lock()
	s.byID[sess.id] = sess
	s.mu.Unlock()
	if ticket != nil {
		s.save()
	}
	setSessionCookie(w, sess.id)
	return sess
}

func setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    id,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *sessions) end(w http.ResponseWriter, r *http.Request) bool {
	saved := true
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.mu.Lock()
		sess := s.byID[c.Value]
		delete(s.byID, c.Value)
		s.mu.Unlock()
		if sess != nil {
			s.save()
			saved = !s.unsaved.Load()
		}
	}
	clearSessionCookie(w)
	return saved
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

func (s *sessions) lookup(r *http.Request) *session {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	sess := s.byID[c.Value]
	s.mu.Unlock()
	if sess == nil {
		return nil
	}
	if s.ended(sess, s.now()) {
		s.forget(sess)
		return nil
	}
	return sess
}

func (s *sessions) forget(sess *session) {
	if s.drop(sess) {
		s.save()
	}
}

func (s *sessions) drop(sess *session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID[sess.id] != sess {
		return false
	}
	delete(s.byID, sess.id)
	return true
}

func (s *sessions) of(name string, now time.Time) []*session {
	s.mu.Lock()
	all := slices.Collect(maps.Values(s.byID))
	s.mu.Unlock()
	return slices.DeleteFunc(all, func(sess *session) bool {
		if s.ended(sess, now) {
			return true
		}
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return sess.ticket == nil || person(user{ticket: sess.ticket}) != name
	})
}

func (s *sessions) ended(sess *session, now time.Time) bool {
	maxAge := s.maxAge
	if sess.cli {
		maxAge = s.cliMaxAge
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	switch {
	case now.Sub(sess.created) >= maxAge:
		return true
	case !sess.cli && s.idle > 0 && now.Sub(sess.used) >= s.idle:
		return true
	case sess.challenge != nil:
		return now.Sub(sess.created) >= challengeLifetime
	case sess.ticket != nil:
		return now.Sub(sess.ticket.Issued) >= pve.TicketLifetime
	default:
		return true
	}
}

func (s *sessions) tend(ctx context.Context) {
	now := s.now()
	s.mu.Lock()
	all := slices.Collect(maps.Values(s.byID))
	s.mu.Unlock()
	var changed atomic.Bool
	var renewals sync.WaitGroup
	slots := make(chan struct{}, renewalsAtOnce)
	for _, sess := range all {
		switch {
		case s.ended(sess, now):
			if s.drop(sess) {
				changed.Store(true)
			}
		default:
			slots <- struct{}{}
			renewals.Go(func() {
				defer func() { <-slots }()
				bounded, cancel := context.WithTimeout(ctx, renewalTimeout)
				defer cancel()
				_, renewed := s.renew(bounded, sess, renewUnusedAfter)
				if s.ended(sess, s.now()) {
					renewed = s.drop(sess)
				}
				if renewed {
					changed.Store(true)
				}
			})
		}
	}
	renewals.Wait()
	if changed.Load() || s.unsaved.Load() {
		s.save()
	}
}

func (s *sessions) pruneEvery(ctx context.Context, d time.Duration) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.save()
			return
		case <-t.C:
			s.tend(ctx)
		}
	}
}

func (s *sessions) signedIn(ctx context.Context, sess *session) *pve.Ticket {
	sess.mu.Lock()
	sess.used = s.now()
	sess.mu.Unlock()
	ticket, changed := s.renew(ctx, sess, renewAfter)
	if changed {
		s.save()
	}
	return ticket
}

func (s *sessions) renew(ctx context.Context, sess *session, after time.Duration) (*pve.Ticket, bool) {
	sess.mu.Lock()
	ticket := sess.ticket
	if ticket == nil || sess.renewing || s.now().Sub(ticket.Issued) < after {
		sess.mu.Unlock()
		return ticket, false
	}
	sess.renewing = true
	sess.mu.Unlock()
	renewed, err := s.accounts.Renew(ctx, ticket)
	sess.mu.Lock()
	sess.renewing = false
	switch {
	case errors.Is(err, pve.ErrAuthentication):
		sess.ticket = nil
	case err == nil:
		sess.ticket = renewed
	}
	current := sess.ticket
	sess.mu.Unlock()
	return current, current != ticket
}

const csrfHeader = "X-Kubehenge-Csrf"

const (
	clientHeader = "X-Kubehenge-Client"
	cliClient    = "cli"
)

func (sess *session) checkCSRF(r *http.Request) bool {
	got := r.Header.Get(csrfHeader)
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(sess.csrf)) == 1
}
