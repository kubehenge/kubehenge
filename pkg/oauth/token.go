package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	grantCode    = "authorization_code"
	grantRefresh = "refresh_token"

	accessPrefix  = "kha_"
	refreshPrefix = "khr_"

	accessLifetime = time.Hour
	// Several windows of one client can refresh at once, so a second use this soon ends nothing.
	refreshGrace = time.Minute

	// RFC 7636 section 4.1.
	minVerifier = 43
	maxVerifier = 128
)

// refusalError is an error of the token or revocation endpoint.
type refusalError struct{ code, description string }

func (r *refusalError) Error() string { return r.code + ": " + r.description }

var errStopped = errors.New("stopped: press Start on Assistants")

var errInvalidGrant = &refusalError{errGrant, "the code or token is not valid"}

type tokenResponse struct {
	Access  string `json:"access_token"`
	Type    string `json:"token_type"`
	Expires int64  `json:"expires_in"`
	Refresh string `json:"refresh_token"`
	Scope   string `json:"scope"`
}

// Access returns the grant an access token opens. It fails with ErrInvalidToken, or with
// ErrUnavailable while the appliance cannot answer.
func (s *Server) Access(ctx context.Context, token string) (string, error) {
	if !s.ready(ctx) {
		return "", ErrUnavailable
	}
	rest, ok := strings.CutPrefix(token, accessPrefix)
	id, named := grantID(rest)
	if !ok || !named {
		return "", ErrInvalidToken
	}
	g, err := s.config.Store.Grant(ctx, id)
	switch {
	case errors.Is(err, ErrNoGrant):
		return "", ErrInvalidToken
	case err != nil:
		slog.ErrorContext(ctx, "OAuth grant store", keyError, err)
		return "", ErrUnavailable
	}
	now := s.config.Now()
	if hash(token) != g.Tokens.Access || g.Stopped || now.Sub(g.Tokens.Rotated) >= accessLifetime || ended(g.Ends, now) {
		return "", ErrInvalidToken
	}
	return id, nil
}

// form reads the form of a token or revocation request and checks its client. It answers itself
// when it returns false.
func (s *Server) form(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	w.Header().Set(cacheControl, noStore)
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err == nil && kind == "application/x-www-form-urlencoded" {
		err = r.ParseForm()
	} else {
		err = errors.New("not a form")
	}
	if err != nil {
		status := http.StatusBadRequest
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, errRequest, "the body is not a form")
		return nil, false
	}
	for name, values := range r.PostForm {
		if len(values) > 1 && name != paramResource {
			writeError(w, http.StatusBadRequest, errRequest, "a parameter is repeated")
			return nil, false
		}
	}
	if _, ok := s.client(r.PostForm.Get(paramClient)); !ok {
		writeError(w, http.StatusBadRequest, "invalid_client", "unknown client_id")
		return nil, false
	}
	if !s.ready(r.Context()) {
		unavailable(w)
		return nil, false
	}
	return r.PostForm, true
}

func fail(ctx context.Context, w http.ResponseWriter, err error) {
	var refused *refusalError
	switch {
	case errors.As(err, &refused):
		writeError(w, http.StatusBadRequest, refused.code, refused.description)
	case errors.Is(err, errStopped):
		w.Header().Set("Retry-After", retryAfter)
		writeError(w, http.StatusServiceUnavailable, errUnavailable, errStopped.Error())
	case errors.Is(err, ErrNoGrant):
		writeError(w, http.StatusBadRequest, errInvalidGrant.code, errInvalidGrant.description)
	default:
		slog.ErrorContext(ctx, "OAuth grant store", keyError, err)
		unavailable(w)
	}
}

// token is the token endpoint for both grant types.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	form, ok := s.form(w, r)
	if !ok {
		return
	}
	var issue func(context.Context, url.Values) (tokenResponse, error)
	switch form.Get("grant_type") {
	case grantCode:
		issue = s.redeem
	case grantRefresh:
		issue = s.refresh
	case "":
		writeError(w, http.StatusBadRequest, errRequest, "grant_type is missing")
		return
	default:
		writeError(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code and refresh_token")
		return
	}
	if issuer := s.issuerFor(r); !ourResource(form, issuer) {
		writeError(w, http.StatusBadRequest, errTarget, useAddress(issuer))
		return
	}
	s.consume.Lock()
	defer s.consume.Unlock()
	// A client that hangs up must not stop a grant from ending or its tokens from being kept.
	ctx := context.WithoutCancel(r.Context())
	s.sweep(ctx)
	response, err := issue(ctx, form)
	if err != nil {
		fail(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// redeem exchanges a code. s.consume is held.
func (s *Server) redeem(ctx context.Context, form url.Values) (tokenResponse, error) {
	var none tokenResponse
	verifier := form.Get("code_verifier")
	if form.Get(paramCode) == "" || !validVerifier(verifier) {
		return none, &refusalError{errRequest, "code and code_verifier are needed"}
	}
	s.mu.Lock()
	c, ok := s.codes[hash(form.Get(paramCode))]
	s.mu.Unlock()
	now := s.config.Now()
	// RFC 6749 has the address repeated here, OAuth 2.1 leaves it out.
	if !ok || c.clientID != form.Get(paramClient) ||
		(form.Has(paramRedirect) && form.Get(paramRedirect) != c.redirect) || hash(verifier) != c.challenge {
		return none, errInvalidGrant
	}
	if c.used {
		if err := s.signOut(ctx, c.grant); err != nil {
			return none, err
		}
		return none, errInvalidGrant
	}
	if now.Sub(c.made) >= codeLifetime {
		return none, errInvalidGrant
	}
	g, err := s.config.Store.Grant(ctx, c.grant)
	if err != nil {
		return none, fmt.Errorf("look up the grant: %w", err)
	}
	response, err := s.issue(ctx, c.grant, rand.Text(), g.Ends, &Tokens{Client: hash(c.clientID)})
	c.used = err == nil
	return response, err
}

// validVerifier checks a code verifier's form.
func validVerifier(v string) bool {
	return len(v) >= minVerifier && len(v) <= maxVerifier && strings.IndexFunc(v, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("-._~", c)
	}) < 0
}

// signOut ends a grant's tokens and keeps the grant, which its client signs in to again.
func (s *Server) signOut(ctx context.Context, id string) error {
	g, err := s.config.Store.Grant(ctx, id)
	if err == nil {
		err = s.config.Store.Save(ctx, id, &Tokens{Client: g.Tokens.Client})
	}
	if err != nil && !errors.Is(err, ErrUnrecorded) && !errors.Is(err, ErrNoGrant) {
		return fmt.Errorf("sign the grant out: %w", err)
	}
	return nil
}

// refresh rotates a refresh token. The previous one gets the same pair again within its grace, and
// ends the grant's tokens after it. s.consume is held.
func (s *Server) refresh(ctx context.Context, form url.Values) (tokenResponse, error) {
	var none tokenResponse
	secret := form.Get("refresh_token")
	if secret == "" {
		return none, &refusalError{errRequest, "refresh_token is missing"}
	}
	id, ok := s.parseRefresh(secret)
	if !ok {
		return none, errInvalidGrant
	}
	g, err := s.config.Store.Grant(ctx, id)
	if err != nil {
		return none, fmt.Errorf("look up the grant: %w", err)
	}
	tokens, now := g.Tokens, s.config.Now()
	if tokens.Client != hash(form.Get(paramClient)) {
		return none, errInvalidGrant
	}
	if g.Stopped {
		// The client keeps its token for when the grant is started.
		return none, errStopped
	}
	switch hash(secret) {
	case tokens.Refresh:
		tokens.Previous = tokens.Refresh
		return s.issue(ctx, id, secret, g.Ends, &tokens)
	case tokens.Previous:
		if now.Sub(tokens.Rotated) < refreshGrace {
			return s.repeat(id, secret, g.Ends, &tokens)
		}
	}
	// An older token may be a stolen one.
	if err := s.signOut(ctx, id); err != nil {
		return none, err
	}
	return none, errInvalidGrant
}

// pair derives a grant's next tokens from a seed, so that they can be given again.
func (s *Server) pair(id, seed string) (string, string) {
	name := base64.RawURLEncoding.EncodeToString([]byte(id))
	body := name + "." + s.mac("next refresh", seed)
	// The access token, then the refresh token.
	return accessPrefix + name + "." + s.mac("next access", seed), refreshPrefix + body + "." + s.mac("refresh", body)
}

// repeat answers with the pair made from seed, if it is still the grant's current one.
func (s *Server) repeat(id, seed string, end time.Time, tokens *Tokens) (tokenResponse, error) {
	now := s.config.Now()
	left := tokens.Rotated.Add(accessLifetime).Sub(now)
	if !end.IsZero() {
		left = min(left, end.Sub(now))
	}
	access, refresh := s.pair(id, seed)
	if left < time.Second || hash(refresh) != tokens.Refresh {
		return tokenResponse{}, errInvalidGrant
	}
	return tokenResponse{
		Access: access, Type: "Bearer", Expires: int64(left / time.Second), Refresh: refresh, Scope: resourceScope,
	}, nil
}

// ended tells whether a grant's end date has passed.
func ended(end, now time.Time) bool { return !end.IsZero() && !now.Before(end) }

// issue makes a new pair of tokens for a grant and keeps their hashes.
func (s *Server) issue(ctx context.Context, id, seed string, end time.Time, tokens *Tokens) (tokenResponse, error) {
	now := s.config.Now()
	if ended(end, now.Add(time.Second)) {
		return tokenResponse{}, errInvalidGrant
	}
	access, refresh := s.pair(id, seed)
	tokens.Access, tokens.Refresh, tokens.Rotated = hash(access), hash(refresh), now
	if err := s.config.Store.Save(ctx, id, tokens); err != nil && !errors.Is(err, ErrUnrecorded) {
		return tokenResponse{}, fmt.Errorf("keep the tokens: %w", err)
	}
	return s.repeat(id, seed, end, tokens)
}

// grantID reads the grant a token names.
func grantID(body string) (string, bool) {
	name, _, found := strings.Cut(body, ".")
	id, err := base64.RawURLEncoding.DecodeString(name)
	return string(id), found && err == nil && len(id) > 0
}

// parseRefresh reads a refresh token this server made, the used ones included.
func (s *Server) parseRefresh(token string) (string, bool) {
	rest, ok := strings.CutPrefix(token, refreshPrefix)
	dot := strings.LastIndexByte(rest, '.')
	if !ok || dot < 0 || !hmac.Equal([]byte(rest[dot+1:]), []byte(s.mac("refresh", rest[:dot]))) {
		return "", false
	}
	return grantID(rest[:dot])
}

// revoke ends the grant of a token (RFC 7009), which kills all of its tokens.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	form, ok := s.form(w, r)
	if !ok {
		return
	}
	if form.Get(paramToken) == "" {
		writeError(w, http.StatusBadRequest, errRequest, "token is missing")
		return
	}
	s.consume.Lock()
	defer s.consume.Unlock()
	if err := s.end(context.WithoutCancel(r.Context()), form.Get(paramToken), form.Get(paramClient)); err != nil {
		fail(r.Context(), w, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// end ends the grant a token belongs to. A token that opens nothing is no error. s.consume is held.
func (s *Server) end(ctx context.Context, token, clientID string) error {
	id, refresh := s.parseRefresh(token)
	if !refresh {
		rest, ok := strings.CutPrefix(token, accessPrefix)
		if !ok {
			return nil
		}
		if id, ok = grantID(rest); !ok {
			return nil
		}
	}
	g, err := s.config.Store.Grant(ctx, id)
	if errors.Is(err, ErrNoGrant) || (err == nil && !refresh && hash(token) != g.Tokens.Access) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up the grant: %w", err)
	}
	if g.Tokens.Client != hash(clientID) {
		return errInvalidGrant
	}
	if err := s.config.Store.End(ctx, id); err != nil {
		return fmt.Errorf("end the grant: %w", err)
	}
	return nil
}
