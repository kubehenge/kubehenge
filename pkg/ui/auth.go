package ui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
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
	User string `json:"user"`
	CSRF string `json:"csrf"`
	// SecondFactor is set while the user still has to give one.
	SecondFactor *secondFactorView `json:"secondFactor,omitempty"`
	// Headlamp is the port of the shared Headlamp server on the interface's host name, if one runs.
	Headlamp int `json:"headlamp,omitempty"`
	// CanCreate tells whether the user may create clusters, so the interface need not offer what
	// the server will refuse. Unset when not known.
	CanCreate *bool `json:"canCreate,omitempty"`
	// CanTrust tells whether the user holds Sys.Modify on the workload pool, which installing
	// Rancher and trusting identity providers of one's own need. Unset when not known.
	CanTrust *bool `json:"canTrust,omitempty"`
	// Namespace is where the interface creates clusters unless the creator chooses another of
	// Namespaces, so it can offer the ones a new cluster can be linked with.
	Namespace string `json:"namespace,omitempty"`
	// Namespaces are every namespace the interface creates and changes clusters in, Namespace
	// first. Unset when not known.
	Namespaces []string `json:"namespaces,omitempty"`
	// CanUseTargetKeys tells whether the user may have a backup target's key put into a cluster.
	// TargetKeys are the backup targets with a stored key. Unset when not known.
	CanUseTargetKeys *bool           `json:"canUseTargetKeys,omitempty"`
	TargetKeys       map[string]bool `json:"targetKeys,omitzero"`
	// Version is the release this server runs.
	Version string `json:"version,omitempty"`
}

// signedInView describes a signed-in session. Where the interface manages clusters is an addition
// to it: a management cluster that does not answer leaves it unknown rather than the user signed
// out.
func (s *Server) signedInView(ctx context.Context, username string, sess *session) sessionView {
	v := sessionView{User: username, Namespace: s.Namespace, Version: release.Version}
	// An API token's requests have no session, nor a CSRF token to send.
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

// withRealm adds the chosen realm to a user name. A name with an @ of its own, such as an Active
// Directory principal name, gets it too, unless what follows its last @ is a realm already.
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
	done, wait := s.limiter.reserve(signInCounts(username, r)...)
	if wait > 0 {
		tooMany(w, signInsFailed, wait)
		return
	}
	s.sessions.end(w, r)
	cli := r.Header.Get(clientHeader) == cliClient
	ticket, challenge, err := s.Accounts.SignIn(r.Context(), username, req.Password)
	refused := errors.Is(err, pve.ErrAuthentication) || refusedAsClient(err)
	// A password that only reaches the second factor clears nothing, or it would undo the count of
	// the factor's wrong codes.
	done(refused, err == nil && ticket != nil)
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
		s.sweepSoon(r.Context(), ticket)
		s.Log.InfoContext(r.Context(), "signed in", "user", ticket.Username, "address", clientAddress(r))
		writeJSON(w, http.StatusOK, s.signedInView(r.Context(), ticket.Username, sess))
		return
	}
	if !challenge.TOTP && !challenge.Yubico && len(challenge.Recovery) == 0 {
		// Recovery keys that are all used leave an empty list, none set up leave none.
		if !challenge.WebAuthn && challenge.Recovery != nil {
			writeError(w, http.StatusUnauthorized, "every recovery key is used. Get new ones from an administrator, or use an API token")
			return
		}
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

// signInWithToken opens a browser session for a Proxmox VE API token, the way in for a user whose
// only second factor is a security key, which answers on Proxmox VE's own page alone. The token
// counts against the same limits as a wrong password, and the session has the same lifetime and
// CSRF token. Its privileges are the token's own, which Proxmox VE already cuts down to its user's
// where the token has privilege separation.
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

// maxUsernameLength is the longest sign-in name Proxmox VE takes, realm included. It answers a
// longer one with a 400 that has nothing to do with the password.
const maxUsernameLength = 64

// signInRefused is the one answer to every refused password. Proxmox VE answers a wrong password,
// an unknown or disabled user and a missing second factor all the same, so this text does too.
const signInRefused = "Sign-in failed. Check the user name, password and realm, or set up the required second factor."

// secondFactorRefused says what a refused second factor can mean. Proxmox VE answers a wrong code,
// a factor locked after too many tries and a cluster without quorum (which cannot write the
// factor's state, a used recovery key or a TOTP code's counter) with the same 401. The user has
// given the right password, so naming them tells no stranger anything.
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

// refusedAsClient tells whether Proxmox VE refused the request itself as malformed or not allowed.
// On a sign-in that must read as a wrong password, since a stranger learns from nothing else.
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
	done, wait := s.limiter.reserve(signInCounts(challenge.Username, r)...)
	if wait > 0 {
		tooMany(w, signInsFailed, wait)
		return
	}
	ticket, err := s.Accounts.Answer(r.Context(), challenge, req.Kind, strings.TrimSpace(req.Code))
	refused := errors.Is(err, pve.ErrAuthentication) || refusedAsClient(err)
	done(refused, err == nil)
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
	s.sweepSoon(r.Context(), ticket)
	s.Log.InfoContext(r.Context(), "signed in", "user", ticket.Username, "address", clientAddress(r), "secondFactor", req.Kind)
	writeJSON(w, http.StatusOK, s.signedInView(r.Context(), ticket.Username, next))
}

func (s *Server) whoAmI(w http.ResponseWriter, r *http.Request, u user) {
	v := s.signedInView(r.Context(), u.ticket.Username, u.session)
	if held, err := s.Accounts.Privileges(r.Context(), u.ticket, s.workloadPoolPath()); err == nil {
		create, trust := held.Has(privChange), held.Has(privKubeconfig)
		v.CanCreate, v.CanTrust = &create, &trust
	}
	if held, err := s.Accounts.Privileges(r.Context(), u.ticket, "/"); err == nil {
		may := !slices.ContainsFunc(setupPrivileges, func(p string) bool { return !held[p] })
		v.CanUseTargetKeys = &may
	}
	v.TargetKeys = s.targetKeys(r.Context())
	writeJSON(w, http.StatusOK, v)
}

// targetKeys tells, for each backup target with a stored key, that it has one. Nil when not known.
func (s *Server) targetKeys(ctx context.Context) map[string]bool {
	kube := s.currentKube()
	if kube == nil {
		return nil
	}
	names, err := s.targetNames(ctx, kube)
	if err != nil {
		return nil
	}
	found := map[string]bool{}
	for _, name := range names {
		// By name: the interface's account may not list Secrets.
		err := kube.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(name)}, &corev1.Secret{})
		switch {
		case err == nil:
			found[name] = true
		case !apierrors.IsNotFound(err):
			return nil
		}
	}
	return found
}

// targetNames are the appliance's backup targets and the classes'.
func (s *Server) targetNames(ctx context.Context, kube client.Client) ([]string, error) {
	var names []string
	if s.Appliance != nil {
		if saved := s.Appliance.SavedSettings(); saved != nil {
			for _, t := range saved.BackupTargets {
				names = append(names, t.Name)
			}
		}
	}
	var classes clusterv1.ClusterClassList
	if err := kube.List(ctx, &classes, client.InNamespace(s.ClassNamespace)); err != nil {
		return nil, fmt.Errorf("listing the classes: %w", err)
	}
	for i := range classes.Items {
		// A class whose targets do not read has no cluster backing up to them.
		targets, _ := provisioner.BackupTargets(&classes.Items[i])
		for _, t := range targets {
			names = append(names, t.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// signOutUnsaved is the code of a sign-out that holds only until a restart.
const signOutUnsaved = "sign-out-unsaved"

// signOut ends the request's session, during an upgrade too.
func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	if sess := s.sessions.lookup(r); sess != nil {
		if !sess.checkCSRF(r) {
			writeError(w, http.StatusForbidden, "missing or wrong CSRF token")
			return
		}
		sess.mu.Lock()
		ticket := sess.ticket
		sess.mu.Unlock()
		if ticket != nil {
			s.Log.InfoContext(r.Context(), "signed out", "user", ticket.Username)
		}
	}
	if !s.sessions.end(w, r) {
		writeCertificateError(w, http.StatusInternalServerError, signOutUnsaved,
			"signed out, but a restart could undo it until the appliance's disk has space", nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// clientAddress is the connection's peer, or behind a trusted proxy (Server.TrustedProxies) the
// client it forwards for. Forwarding headers from any other peer are not believed.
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

// signInCounts are what a guess at a user's password or second factor counts against: the user at
// the client's address, and the address whichever user it names. Nothing counts per user alone,
// which would let anyone lock root@pam or any administrator out from anywhere. Proxmox VE's own
// page has no such count either.
func signInCounts(username string, r *http.Request) []count {
	address := clientAddress(r)
	return []count{
		{key: "user:" + strings.ToLower(username) + "\x00" + address, allowed: failuresAllowed, clears: true},
		{key: "address:" + address, allowed: addressFailuresAllowed, unless: "user:" + strings.ToLower(username) + "\x00" + address},
	}
}

// passphraseCount is what a guess at the appliance's state passphrase counts against: the
// signed-in user who makes it.
func passphraseCount(u user) count {
	return count{key: "passphrase:" + u.ticket.Username, allowed: failuresAllowed, clears: true}
}

// maxLimiterKeys bounds the memory an attacker can make the limiter use with many keys.
const maxLimiterKeys = 10000

// count is one key a guess counts against, with the failures it allows within the window. clears is
// whether a right guess forgets them. An address's stay, or one account of an attacker's own would
// reset the count of every other account guessed from there. unless names the key whose right guess
// exempts it from this count from then on.
type count struct {
	key     string
	allowed int
	clears  bool
	unless  string
}

// limiter makes a key wait before each guess once it has used up its failures within window, so
// passwords and codes cannot be guessed quickly through the interface.
type limiter struct {
	window time.Duration
	now    func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
	// pending are the guesses still being checked, by key, which count as failures until they are
	// known: parallel requests would otherwise all pass before the first of them failed.
	pending map[string]int
	// known are the keys that have guessed right since the start.
	known map[string]bool
}

func newLimiter(window time.Duration) *limiter {
	return &limiter{window: window, now: time.Now, failures: map[string][]time.Time{}, pending: map[string]int{}, known: map[string]bool{}}
}

// reserve takes a guess from every count and returns what to call once the guess is checked, with
// whether it was wrong or right. Where one of the counts has to wait, it takes none and returns how
// long.
func (l *limiter) reserve(counts ...count) (func(wrong, right bool), time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	all := counts
	counts = slices.DeleteFunc(slices.Clone(counts), func(c count) bool { return l.known[c.unless] })
	var wait time.Duration
	for _, c := range counts {
		failed := l.recent(c.key, now)
		over := len(failed) + l.pending[c.key] - c.allowed
		if over < 0 {
			continue
		}
		left := holdOff(over)
		if l.pending[c.key] == 0 {
			left -= now.Sub(failed[len(failed)-1])
		}
		wait = max(wait, left)
	}
	if wait > 0 {
		return nil, wait
	}
	for _, c := range counts {
		l.pending[c.key]++
	}
	var once sync.Once
	return func(wrong, right bool) {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.settle(counts)
			switch {
			case wrong:
				l.fail(counts)
			case right:
				l.clear(counts)
				l.remember(all)
			}
		})
	}, 0
}

// holdOff is the wait after the over'th failure beyond those allowed: 1 s, doubling to a minute.
func holdOff(over int) time.Duration {
	// Enough doublings to pass a minute, and few enough not to overflow.
	const doublings = 6
	return min(time.Second<<min(over, doublings), time.Minute)
}

// clear forgets the failures of each count that was waiting and clears. l.mu is held.
func (l *limiter) clear(counts []count) {
	now := l.now()
	for _, c := range counts {
		if c.clears && len(l.recent(c.key, now)) >= c.allowed {
			delete(l.failures, c.key)
		}
	}
}

// remember keeps who guessed right, so that others at their address cannot make them wait. l.mu is
// held.
func (l *limiter) remember(counts []count) {
	for _, c := range counts {
		if c.unless != "" && len(l.known) < maxLimiterKeys {
			l.known[c.unless] = true
		}
	}
}

const (
	signInsFailed    = "failed sign-ins"
	passphrasesWrong = "wrong passphrases"
)

func tooManyMessage(what string, wait time.Duration) string {
	return fmt.Sprintf("too many %s. Try again in %d s", what, seconds(wait))
}

func seconds(wait time.Duration) int {
	return int(math.Ceil(wait.Seconds()))
}

// tooMany refuses a guess that has to wait, naming the seconds left.
func tooMany(w http.ResponseWriter, what string, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(seconds(wait)))
	writeError(w, http.StatusTooManyRequests, tooManyMessage(what, wait))
}

// settle gives back the guesses counts took. l.mu is held.
func (l *limiter) settle(counts []count) {
	for _, c := range counts {
		l.pending[c.key]--
		if l.pending[c.key] <= 0 {
			delete(l.pending, c.key)
		}
	}
}

// fail records a wrong guess against counts. l.mu is held.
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
