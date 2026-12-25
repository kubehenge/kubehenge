package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	pendingLifetime = 10 * time.Minute
	codeLifetime    = time.Minute
	maxPending      = 100
	codePrefix      = "khx_"
)

// pending is a checked authorisation request that waits for the consent page's answer.
type pending struct {
	clientID  string
	name      string
	redirect  string
	state     string
	challenge string
	expires   time.Time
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
	ID   string `json:"id"`
	Name string `json:"name"`
	// Host is where the answer goes.
	Host     string `json:"host"`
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
	return Request{ID: id, Name: p.name, Host: u.Host, Loopback: loopback(u.Hostname())}, nil
}

// Finish decides a request with the consent page's answer and returns where the browser goes.
// A request the store refuses to make a grant for stays, so the page can try again.
func (s *Server) Finish(ctx context.Context, id, viewer string, allow bool, answer json.RawMessage) (string, error) {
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
		return s.answer(p.redirect, p.state, url.Values{keyError: {"access_denied"}}), nil
	}
	if !s.ready(ctx) {
		return "", ErrUnavailable
	}
	grant, err := s.config.Store.Make(ctx, Client{ID: p.clientID, Name: p.name}, answer)
	if err != nil {
		return "", fmt.Errorf("make the grant: %w", err)
	}
	decided = true
	secret := codePrefix + rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.config.Now()
	maps.DeleteFunc(s.codes, func(_ string, c *code) bool { return now.Sub(c.made) >= codeLifetime })
	s.codes[hash(secret)] = &code{clientID: p.clientID, redirect: p.redirect, challenge: p.challenge, grant: grant, made: now}
	return s.answer(p.redirect, p.state, url.Values{paramCode: {secret}}), nil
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
	failure := s.checkAuthorisation(q)
	var id string
	if failure == "" {
		id = s.keep(&pending{
			clientID: q.Get(paramClient), name: reg.Name, redirect: redirect, state: state,
			challenge: q.Get("code_challenge"),
		})
		if id == "" {
			failure = errUnavailable
		}
	}
	if failure != "" {
		http.Redirect(w, r, s.answer(redirect, state, url.Values{keyError: {failure}}), http.StatusFound) //nolint:gosec // a registered address
		return
	}
	http.Redirect(w, r, s.issuer()+ConsentPath+"?request="+id, http.StatusFound)
}

// checkAuthorisation returns the error code of a request whose client and address hold, or "".
func (s *Server) checkAuthorisation(q url.Values) string {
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
	case !s.ourResource(q):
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
func (s *Server) ourResource(q url.Values) bool {
	values, given := q[paramResource]
	if !given {
		return true
	}
	if len(values) != 1 {
		return false
	}
	u, err := url.Parse(values[0])
	if err != nil {
		return false
	}
	// The MCP specification asks to accept a scheme and host in capitals.
	u.Host = strings.ToLower(u.Host)
	issuer, err := url.Parse(s.issuer())
	if err != nil {
		return false
	}
	issuer.Host = strings.ToLower(issuer.Host)
	return u.String() == issuer.String()+resourcePath
}

// keep stores a pending request and returns its ID, or "" when too many wait.
func (s *Server) keep(p *pending) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.config.Now()
	maps.DeleteFunc(s.pending, func(_ string, other *pending) bool { return !now.Before(other.expires) })
	if len(s.pending) >= maxPending {
		return ""
	}
	id := rand.Text()
	p.expires = now.Add(pendingLifetime)
	s.pending[id] = p
	return id
}

// answer is the client's address with the authorisation response, which names the issuer (RFC 9207).
func (s *Server) answer(redirect, state string, params url.Values) string {
	params.Set("iss", s.issuer())
	if state != "" {
		params.Set(paramState, state)
	}
	separator := "?"
	if strings.Contains(redirect, "?") {
		separator = "&"
	}
	return redirect + separator + params.Encode()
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
