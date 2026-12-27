package oauth

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	// Longer than an OpenID sign-in may take, which the consent page may wait through.
	pendingLifetime = 20 * time.Minute
	codeLifetime    = time.Minute
	maxPending      = 100
	maxPerAddress   = 5
	// Longer than a code lives, since a grant is made a little before its code.
	unusedLifetime = 5 * time.Minute
	codePrefix     = "khx_"
)

// pending is a checked authorisation request that waits for the consent page's answer.
type pending struct {
	clientID  string
	name      string
	redirect  string
	state     string
	challenge string
	// issuer is the address the client asked at, which the answer names.
	issuer string
	// fingerprint names the certificate the browser was served, for the client to compare.
	fingerprint string
	expires     time.Time
	from        string
	// viewer is the user who saw it first, who alone may decide it.
	viewer   string
	deciding bool
}

type code struct {
	clientID  string
	redirect  string
	challenge string
	grant     string
	made      time.Time
	used      bool
}

// Request is what the consent page shows.
type Request struct {
	ID       string `json:"id"`
	ClientID string `json:"-"`
	Name     string `json:"name"`
	// Host is where the answer goes.
	Host string `json:"host"`
	// Onward is where that host passes the answer on to, if it does.
	Onward   string `json:"onward,omitempty"`
	Loopback bool   `json:"loopback"`
}

// Pending returns a waiting request to the signed-in viewer.
func (s *Server) Pending(id, viewer string) (Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.find(id, viewer)
	if !ok {
		return Request{}, ErrNoRequest
	}
	p.viewer = viewer
	// The address was parsed when the request was checked.
	u, _ := url.Parse(p.redirect)
	shown := Request{ID: id, ClientID: p.clientID, Name: p.name, Host: u.Host, Loopback: loopback(u.Hostname())}
	if to, _ := passedOn(p.redirect, p.state); to != nil {
		shown.Onward, shown.Loopback = to.Scheme+"://"+to.Host, loopback(strings.ToLower(to.Hostname()))
	}
	return shown, nil
}

// passedOn is the address in state that vscode.dev sends the answer on to, and nil for a loopback
// redirect. It reports false for a state that is not such an address.
func passedOn(redirect, state string) (*url.URL, bool) {
	if u, ok := redirectURL(redirect); !ok || u.Scheme == schemeHTTP || knownClients[redirect] != "" {
		return nil, true
	}
	to, err := url.Parse(state)
	if err != nil || to.Scheme == "" || to.Host == "" || to.User != nil {
		return nil, false
	}
	return to, true
}

// Finish decides a request with the consent page's answer and returns where the browser goes.
// A request the store refuses to make a grant for stays, so the page can try again.
func (s *Server) Finish(ctx context.Context, id, viewer string, allow bool, answer json.RawMessage) (string, error) { //nolint:revive // flag-parameter: allow is the viewer's answer, not a mode
	p, ok := s.claim(id, viewer)
	if !ok {
		return "", ErrNoRequest
	}
	decided := false
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		p.deciding = false
		if decided {
			delete(s.pending, id)
		}
	}()
	if !allow {
		decided = true
		return redirected(p, url.Values{keyError: {"access_denied"}}), nil
	}
	if !s.ready(ctx) {
		return "", ErrUnavailable
	}
	grant, err := s.config.Store.Make(ctx, Client{ID: p.clientID, Name: p.name}, answer)
	if err != nil && !errors.Is(err, ErrUnrecorded) {
		return "", fmt.Errorf("make the grant: %w", err)
	}
	decided = true
	// The page does not wait for a token request that holds the lock.
	if s.consume.TryLock() {
		s.sweep(context.WithoutCancel(ctx))
		s.consume.Unlock()
	}
	secret := codePrefix + rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.codes[hash(secret)] = &code{
		clientID: p.clientID, redirect: p.redirect, challenge: p.challenge, grant: grant, made: s.config.Now(),
	}
	return redirected(p, url.Values{paramCode: {secret}}), nil
}

// Tidy ends the grants that never got their tokens. The appliance runs it at start and every minute.
func (s *Server) Tidy(ctx context.Context) {
	if !s.ready(ctx) {
		return
	}
	s.consume.Lock()
	defer s.consume.Unlock()
	s.sweep(ctx)
}

// sweep ends the new grants of codes that ran out unused, and tries again next time where that
// fails. The store finds those whose code a restart lost. A used code is kept for as long as an
// access token lives, to notice a second use. s.consume is held.
func (s *Server) sweep(ctx context.Context) {
	s.mu.Lock()
	codes := maps.Clone(s.codes)
	s.mu.Unlock()
	now := s.config.Now()
	if err := s.config.Store.EndUnused(ctx, now.Add(-unusedLifetime)); err != nil {
		slog.ErrorContext(ctx, "OAuth grant store", keyError, err)
	}
	for key, c := range codes {
		if age := now.Sub(c.made); age < codeLifetime || (c.used && age < accessLifetime) {
			continue
		}
		if !c.used {
			if err := s.endNew(ctx, c.grant); err != nil && !errors.Is(err, ErrNoGrant) {
				slog.ErrorContext(ctx, "OAuth grant store", keyError, err)
				continue
			}
		}
		s.mu.Lock()
		delete(s.codes, key)
		s.mu.Unlock()
	}
}

// endNew ends a grant that never had tokens. One signed in to anew stays.
func (s *Server) endNew(ctx context.Context, id string) error {
	g, err := s.config.Store.Grant(ctx, id)
	if err == nil && g.Tokens.Client == "" {
		err = s.config.Store.End(ctx, id)
	}
	if err != nil {
		return fmt.Errorf("end the grant: %w", err)
	}
	return nil
}

// authorise checks an authorisation request and sends the browser to the consent page. Nothing is
// redirected before both the client and its address are checked (RFC 6749 section 4.1.2.1).
func (s *Server) authorise(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(cacheControl, noStore)
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(r.URL.RawQuery) > maxBody || len(q[paramClient]) != 1 || len(q[paramRedirect]) != 1 {
		http.Error(w, errRequest, http.StatusBadRequest)
		return
	}
	reg, ok := s.client(q.Get(paramClient))
	if !ok {
		http.Error(w, "invalid_request: unknown client_id", http.StatusBadRequest)
		return
	}
	redirect := q.Get(paramRedirect)
	if !registered(reg, redirect) {
		http.Error(w, "invalid_request: redirect_uri is not registered", http.StatusBadRequest)
		return
	}
	if !s.ready(r.Context()) {
		unavailable(w)
		return
	}
	state := q.Get(paramState)
	// Refused here, since an error answer would follow the same state.
	if _, ok := passedOn(redirect, state); !ok {
		http.Error(w, "invalid_request: state is not an address", http.StatusBadRequest)
		return
	}
	p := &pending{
		clientID: q.Get(paramClient), name: cmp.Or(knownClients[redirect], reg.Name), redirect: redirect, state: state,
		challenge: q.Get("code_challenge"), from: s.config.Address(r), issuer: s.issuerFor(r), fingerprint: s.fingerprint(r),
	}
	failure := checkAuthorisation(q, p.issuer)
	var id string
	if failure == "" {
		if id = s.keep(p); id == "" {
			failure = errUnavailable
		}
	}
	if failure != "" {
		params := url.Values{keyError: {failure}}
		if failure == errTarget {
			params.Set("error_description", useAddress(p.issuer))
		}
		http.Redirect(w, r, redirected(p, params), http.StatusFound)
		return
	}
	http.Redirect(w, r, p.issuer+ConsentPath+"?request="+id, http.StatusFound) //nolint:gosec // one of the certificate's names
}

// fingerprint is the redirect's value for the certificate r was served with.
func (s *Server) fingerprint(r *http.Request) string {
	if s.config.Fingerprint == nil {
		return ""
	}
	sum, proxied := s.config.Fingerprint(r)
	if proxied {
		return proxiedPrint
	}
	return hex.EncodeToString(sum)
}

// useAddress is what a refused address is told.
func useAddress(issuer string) string { return "use " + issuer + resourcePath }

// checkAuthorisation returns the error code of a request whose client and address hold, or "".
func checkAuthorisation(q url.Values, issuer string) string {
	for name, values := range q {
		if len(values) > 1 && name != paramResource {
			return errRequest
		}
	}
	switch {
	case q.Get("response_type") == "":
		return errRequest
	case q.Get("response_type") != paramCode:
		return "unsupported_response_type"
	case q.Get("code_challenge_method") != "S256" || !validChallenge(q.Get("code_challenge")):
		return errRequest
	case !ourResource(q, issuer):
		return errTarget
	default:
		return ""
	}
}

func validChallenge(challenge string) bool {
	sum, err := base64.RawURLEncoding.Strict().DecodeString(challenge)
	return err == nil && len(sum) == sha256.Size
}

// ourResource checks the resource parameter (RFC 8707). Without one the tokens are for /mcp.
func ourResource(q url.Values, address string) bool {
	values, given := q[paramResource]
	if !given {
		return true
	}
	if slices.ContainsFunc(values, func(v string) bool { return v != values[0] }) {
		return false
	}
	u, err := url.Parse(values[0])
	if err != nil {
		return false
	}
	// The MCP specification asks to accept a scheme and host in capitals.
	u.Host = strings.ToLower(u.Host)
	issuer, err := url.Parse(address)
	if err != nil {
		return false
	}
	issuer.Host = strings.ToLower(issuer.Host)
	return u.String() == issuer.String()+resourcePath
}

// keep stores a pending request and returns its ID, or "" when too many opened ones wait.
func (s *Server) keep(p *pending) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.config.Now()
	maps.DeleteFunc(s.pending, func(_ string, other *pending) bool { return !now.Before(other.expires) })
	same := 0
	for _, other := range s.pending {
		if other.from == p.from {
			same++
		}
	}
	mine := func(other *pending) bool { return other.from == p.from }
	if same >= maxPerAddress && !s.drop(mine) {
		return ""
	}
	if len(s.pending) >= maxPending && !s.drop(mine) && !s.drop(func(*pending) bool { return true }) {
		return ""
	}
	id := rand.Text()
	p.expires = now.Add(pendingLifetime)
	s.pending[id] = p
	return id
}

// drop removes the oldest matching request that nobody has opened. s.mu is held.
func (s *Server) drop(match func(*pending) bool) bool {
	oldest := ""
	for id, p := range s.pending {
		if p.viewer == "" && match(p) && (oldest == "" || p.expires.Before(s.pending[oldest].expires)) {
			oldest = id
		}
	}
	delete(s.pending, oldest)
	return oldest != ""
}

// redirected is the client's address with the authorisation response, which names the issuer (RFC 9207).
func redirected(p *pending, params url.Values) string {
	// The address was parsed when the request was checked.
	u, _ := url.Parse(p.redirect)
	query := u.Query()
	query.Del(paramCode)
	query.Del(paramState)
	maps.Copy(query, params)
	query.Set("iss", p.issuer)
	if p.fingerprint != "" {
		query.Set(paramFingerprint, p.fingerprint)
	}
	if p.state != "" {
		query.Set(paramState, p.state)
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// find returns the viewer's pending request. s.mu is held.
func (s *Server) find(id, viewer string) (*pending, bool) {
	p, ok := s.pending[id]
	if !ok || viewer == "" || p.deciding || !s.config.Now().Before(p.expires) || (p.viewer != "" && p.viewer != viewer) {
		return nil, false
	}
	return p, true
}

// claim takes a request for one decision.
func (s *Server) claim(id, viewer string) (*pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.find(id, viewer)
	if ok {
		p.viewer, p.deciding = viewer, true
	}
	return p, ok
}
