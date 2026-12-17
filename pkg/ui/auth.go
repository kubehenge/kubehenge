package ui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/release"
)

func (s *Server) realms(w http.ResponseWriter, r *http.Request) {
	realms, err := s.Accounts.Realms(r.Context())
	if err != nil {
		s.anonymousProxmoxError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, realms)
}

type sessionView struct {
	User             string            `json:"user"`
	CSRF             string            `json:"csrf"`
	SecondFactor     *secondFactorView `json:"secondFactor,omitempty"`
	Headlamp         int               `json:"headlamp,omitempty"`
	CanCreate        *bool             `json:"canCreate,omitempty"`
	CanTrust         *bool             `json:"canTrust,omitempty"`
	Namespace        string            `json:"namespace,omitempty"`
	Namespaces       []string          `json:"namespaces,omitempty"`
	SharedBackupKeys map[string]bool   `json:"sharedBackupKeys,omitempty"`
	Version          string            `json:"version,omitempty"`
}

func (s *Server) signedInView(ctx context.Context, username string, sess *session) sessionView {
	v := sessionView{User: username, Namespace: s.Namespace, Version: release.Version}
	if sess != nil {
		v.CSRF = sess.csrf
	}
	if namespaces, err := s.namespaces(ctx, s.currentKube()); err == nil {
		v.Namespace, v.Namespaces = namespaces[0], namespaces
	} else {
		s.Log.ErrorContext(ctx, "reading the namespaces the interface manages", "error", err)
	}
	if s.Headlamp != nil {
		v.Headlamp = s.Headlamp.Port
	}
	return v
}

type secondFactorView struct {
	TOTP     bool  `json:"totp"`
	Yubico   bool  `json:"yubico"`
	Recovery []int `json:"recovery,omitempty"`
}

func (s *Server) withRealm(ctx context.Context, username, realm string) string {
	at := strings.LastIndex(username, "@")
	switch {
	case realm == "" || username == "":
		return username
	case at < 0:
		return username + "@" + realm
	}
	realms, err := s.Accounts.Realms(ctx)
	if err != nil || slices.ContainsFunc(realms, func(r pve.Realm) bool { return r.Realm == username[at+1:] }) {
		return username
	}
	return username + "@" + realm
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Realm    string `json:"realm"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	username := s.withRealm(r.Context(), req.Username, req.Realm)
	if req.Username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "enter a user name and password")
		return
	}
	if utf8.RuneCountInString(username) > maxUsernameLength {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("the user name and realm together are at most %d characters", maxUsernameLength))
		return
	}
	done, ok := s.limiter.reserve(signInCounts(username, r)...)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too many failed sign-ins. Try again later")
		return
	}
	s.sessions.end(w, r)
	cli := r.Header.Get(clientHeader) == cliClient
	ticket, challenge, err := s.Accounts.SignIn(r.Context(), username, req.Password)
	refused := errors.Is(err, pve.ErrAuthentication) || refusedAsClient(err)
	done(refused)
	if err != nil {
		if refused {
			s.Log.InfoContext(r.Context(), "sign-in refused", "user", username, "address", clientAddress(r), "error", err)
			writeError(w, http.StatusUnauthorized, signInRefused)
			return
		}
		s.anonymousProxmoxError(w, r, err)
		return
	}
	if ticket != nil {
		sess := s.sessions.start(w, ticket, nil, cli)
		s.Log.InfoContext(r.Context(), "signed in", "user", ticket.Username, "address", clientAddress(r))
		writeJSON(w, http.StatusOK, s.signedInView(r.Context(), ticket.Username, sess))
		return
	}
	if !challenge.TOTP && !challenge.Yubico && len(challenge.Recovery) == 0 {
		writeError(w, http.StatusUnauthorized, "security keys work only in Proxmox VE. Sign in with an API token instead")
		return
	}
	sess := s.sessions.start(w, nil, challenge, cli)
	writeJSON(w, http.StatusOK, sessionView{
		User: challenge.Username,
		CSRF: sess.csrf,
		SecondFactor: &secondFactorView{
			TOTP: challenge.TOTP, Yubico: challenge.Yubico, Recovery: challenge.Recovery,
		},
	})
}

func (s *Server) signInWithToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	id, secret := strings.TrimSpace(req.ID), strings.TrimSpace(req.Secret)
	if id == "" || secret == "" {
		writeError(w, http.StatusBadRequest, "enter the token ID and secret")
		return
	}
	ticket := s.tokenUser(w, r, id+"="+secret)
	if ticket == nil {
		return
	}
	s.sessions.end(w, r)
	sess := s.sessions.start(w, ticket, nil, false)
	s.Log.InfoContext(r.Context(), "signed in", "user", ticket.Username, "address", clientAddress(r), "via", "token")
	writeJSON(w, http.StatusOK, s.signedInView(r.Context(), ticket.Username, sess))
}

const maxUsernameLength = 64

const signInRefused = "Sign-in failed. Check the user name, password and realm, or set up the required second factor."

func secondFactorRefused(kind string, c *pve.Challenge) string {
	switch {
	case kind == "recovery":
		return "Wrong recovery key, or the cluster has no quorum. Without quorum, use a node's console."
	case len(c.Recovery) > 0:
		return "Wrong code, a locked factor or a cluster without quorum. A recovery key unlocks a locked factor. Without quorum, use a node's console."
	default:
		return "Wrong code, a locked factor or a cluster without quorum. An administrator resets a locked factor. Without quorum, use a node's console."
	}
}

func refusedAsClient(err error) bool {
	apiErr, ok := errors.AsType[*pve.APIError](err)
	return ok && strings.HasPrefix(apiErr.Status, "4")
}

func (s *Server) secondFactor(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.lookup(r)
	if sess == nil || !sess.checkCSRF(r) {
		writeError(w, http.StatusUnauthorized, "sign in with your password first")
		return
	}
	sess.mu.Lock()
	challenge := sess.challenge
	sess.mu.Unlock()
	if challenge == nil {
		writeError(w, http.StatusConflict, "already signed in")
		return
	}
	var req struct {
		Kind string `json:"kind"`
		Code string `json:"code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	switch req.Kind {
	case "totp", "yubico", "recovery":
	default:
		writeError(w, http.StatusBadRequest, "kind is totp, yubico or recovery")
		return
	}
	done, ok := s.limiter.reserve(signInCounts(challenge.Username, r)...)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too many failed sign-ins. Try again later")
		return
	}
	ticket, err := s.Accounts.Answer(r.Context(), challenge, req.Kind, strings.TrimSpace(req.Code))
	refused := errors.Is(err, pve.ErrAuthentication) || refusedAsClient(err)
	done(refused)
	if err != nil {
		if refused {
			s.Log.InfoContext(r.Context(), "second factor refused", "user", challenge.Username, "address", clientAddress(r), "error", err)
			writeError(w, http.StatusUnauthorized, secondFactorRefused(req.Kind, challenge))
			return
		}
		s.anonymousProxmoxError(w, r, err)
		return
	}
	s.sessions.end(w, r)
	next := s.sessions.start(w, ticket, nil, sess.cli)
	s.Log.InfoContext(r.Context(), "signed in", "user", ticket.Username, "address", clientAddress(r), "secondFactor", req.Kind)
	writeJSON(w, http.StatusOK, s.signedInView(r.Context(), ticket.Username, next))
}

func (s *Server) whoAmI(w http.ResponseWriter, r *http.Request, u user) {
	v := s.signedInView(r.Context(), u.ticket.Username, u.session)
	if held, err := s.Accounts.Privileges(r.Context(), u.ticket, s.workloadPoolPath()); err == nil {
		create, trust := held.Has(privChange), held.Has(privKubeconfig)
		v.CanCreate, v.CanTrust = &create, &trust
	}
	namespaces := v.Namespaces
	if len(namespaces) == 0 {
		namespaces = []string{v.Namespace}
	}
	v.SharedBackupKeys = sharedBackupKeys(r.Context(), s.currentKube(), namespaces)
	writeJSON(w, http.StatusOK, v)
}

func sharedBackupKeys(ctx context.Context, kube client.Client, namespaces []string) map[string]bool {
	if kube == nil {
		return nil
	}
	found := map[string]bool{}
	for _, ns := range namespaces {
		err := kube.Get(ctx, client.ObjectKey{Namespace: ns, Name: provisioner.CredentialName("", "backup")}, &corev1.Secret{})
		switch {
		case err == nil:
			found[ns] = true
		case apierrors.IsNotFound(err):
			found[ns] = false
		}
	}
	return found
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request, u user) {
	s.sessions.end(w, r)
	s.Log.InfoContext(r.Context(), "signed out", "user", u.ticket.Username)
	w.WriteHeader(http.StatusNoContent)
}

func clientAddress(r *http.Request) string {
	if peer, ok := r.Context().Value(clientAddressKey{}).(string); ok {
		return peer
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func signInCounts(username string, r *http.Request) []count {
	address := clientAddress(r)
	return []count{
		{key: "user:" + strings.ToLower(username) + "\x00" + address, allowed: failuresAllowed},
		{key: "address:" + address, allowed: addressFailuresAllowed},
	}
}

func passphraseCount(u user) count {
	return count{key: "passphrase:" + u.ticket.Username, allowed: failuresAllowed}
}

const maxLimiterKeys = 10000

type count struct {
	key     string
	allowed int
}

type limiter struct {
	window time.Duration
	now    func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
	pending  map[string]int
}

func newLimiter(window time.Duration) *limiter {
	return &limiter{window: window, now: time.Now, failures: map[string][]time.Time{}, pending: map[string]int{}}
}

func (l *limiter) reserve(counts ...count) (func(failed bool), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, c := range counts {
		if len(l.recent(c.key, now))+l.pending[c.key] >= c.allowed {
			return nil, false
		}
	}
	for _, c := range counts {
		l.pending[c.key]++
	}
	var once sync.Once
	return func(failed bool) {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.settle(counts)
			if failed {
				l.fail(counts)
			}
		})
	}, true
}

func (l *limiter) settle(counts []count) {
	for _, c := range counts {
		l.pending[c.key]--
		if l.pending[c.key] <= 0 {
			delete(l.pending, c.key)
		}
	}
}

func (l *limiter) fail(counts []count) {
	now := l.now()
	for _, c := range counts {
		l.failures[c.key] = append(l.recent(c.key, now), now)
	}
	if len(l.failures) > maxLimiterKeys {
		for k := range l.failures {
			if len(l.recent(k, now)) == 0 {
				delete(l.failures, k)
			}
		}
	}
}

func (l *limiter) recent(key string, now time.Time) []time.Time {
	times := l.failures[key]
	i := 0
	for i < len(times) && now.Sub(times[i]) >= l.window {
		i++
	}
	if i == len(times) {
		delete(l.failures, key)
		return nil
	}
	l.failures[key] = times[i:]
	return times[i:]
}
