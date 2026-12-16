package ui

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// APITokens are the Proxmox VE API tokens a user manages for themselves. Proxmox VE asks no
// privilege for that, only that the user is signed in with a password and not with a token.
type APITokens interface {
	ListTokens(ctx context.Context, t *pve.Ticket, userid string) ([]pve.APIToken, error)
	CreateToken(ctx context.Context, t *pve.Ticket, userid, name, comment string, expire int64, privsep bool) (id, secret string, err error)
	DeleteToken(ctx context.Context, t *pve.Ticket, userid, name string) error
}

const (
	// defaultTokenDays is how long a token lasts when the request does not say.
	defaultTokenDays = 365
	// maxTokenDays bounds the expiry to ten years.
	maxTokenDays    = 3650
	maxTokenName    = 64
	maxTokenNote    = 255
	secondsPerDay   = 24 * 60 * 60
	keyLoginRefused = "Proxmox VE refuses token management to an API token. Sign in with a password"
	keyNameRule     = "a token name starts with a letter and holds letters, digits, dots, dashes and underscores"
)

var tokenName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]+$`)

// apiTokenView is one token of the user, never with its secret.
type apiTokenView struct {
	Name    string     `json:"name"`
	Comment string     `json:"comment,omitempty"`
	Expires *time.Time `json:"expires,omitempty"`
	PrivSep bool       `json:"privsep"`
}

// apiTokensView is the user's tokens. ReadOnly says why they cannot be changed, when they cannot.
type apiTokensView struct {
	User     string         `json:"user"`
	ReadOnly string         `json:"readOnly,omitempty"`
	Tokens   []apiTokenView `json:"tokens"`
}

// tokenOwner is the user whose tokens a request manages, or "" for one signed in with a token.
func tokenOwner(u user) string {
	if u.ticket.Token != "" || strings.Contains(u.ticket.Username, "!") {
		return ""
	}
	return u.ticket.Username
}

func (s *Server) apiTokens(w http.ResponseWriter, r *http.Request, u user) {
	owner := tokenOwner(u)
	if owner == "" {
		user, _, _ := strings.Cut(u.ticket.Username, "!")
		writeJSON(w, http.StatusOK, apiTokensView{User: user, ReadOnly: keyLoginRefused, Tokens: []apiTokenView{}})
		return
	}
	listed, err := s.Accounts.ListTokens(r.Context(), u.ticket, owner)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	v := apiTokensView{User: owner, Tokens: make([]apiTokenView, 0, len(listed))}
	for _, t := range listed {
		tv := apiTokenView{Name: t.Name, Comment: t.Comment, PrivSep: t.PrivSep}
		if t.Expire > 0 {
			at := time.Unix(t.Expire, 0).UTC()
			tv.Expires = &at
		}
		v.Tokens = append(v.Tokens, tv)
	}
	writeJSON(w, http.StatusOK, v)
}

// newAPIToken is a request for a token. A missing ExpireDays is a year and 0 is no expiry. A
// missing PrivSep separates the token's privileges from the user's.
type newAPIToken struct {
	Name       string `json:"name"`
	Comment    string `json:"comment"`
	ExpireDays *int   `json:"expireDays"`
	PrivSep    *bool  `json:"privsep"`
}

// problem is what is wrong with the request, or "".
func (n *newAPIToken) problem() string {
	switch {
	case len(n.Name) < 2 || len(n.Name) > maxTokenName || !tokenName.MatchString(n.Name):
		return keyNameRule
	case utf8.RuneCountInString(n.Comment) > maxTokenNote || strings.ContainsFunc(n.Comment, unicode.IsControl):
		return "the comment is at most 255 characters on one line"
	case n.ExpireDays != nil && (*n.ExpireDays < 0 || *n.ExpireDays > maxTokenDays):
		return "the expiry is 0 to 3650 days"
	}
	return ""
}

// createdAPIToken is a new token with its secret, which Proxmox VE gives once.
type createdAPIToken struct {
	ID      string     `json:"id"`
	Secret  string     `json:"secret"`
	PrivSep bool       `json:"privsep"`
	Expires *time.Time `json:"expires,omitempty"`
}

func (s *Server) createAPIToken(w http.ResponseWriter, r *http.Request, u user) {
	owner := tokenOwner(u)
	if owner == "" {
		writeError(w, http.StatusForbidden, keyLoginRefused)
		return
	}
	var req newAPIToken
	if !readJSON(w, r, &req) {
		return
	}
	if problem := req.problem(); problem != "" {
		writeError(w, http.StatusUnprocessableEntity, problem)
		return
	}
	days := defaultTokenDays
	if req.ExpireDays != nil {
		days = *req.ExpireDays
	}
	privsep := req.PrivSep == nil || *req.PrivSep
	made := createdAPIToken{PrivSep: privsep}
	var expireSec int64
	if days > 0 {
		at := time.Now().Add(time.Duration(days) * secondsPerDay * time.Second).UTC()
		expireSec, made.Expires = at.Unix(), &at
	}
	id, secret, err := s.Accounts.CreateToken(r.Context(), u.ticket, owner, req.Name, req.Comment, expireSec, privsep)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	made.ID, made.Secret = id, secret
	s.Log.InfoContext(r.Context(), "made an API token", "user", owner, "token", id, "privsep", privsep)
	writeJSON(w, http.StatusCreated, made)
}

func (s *Server) deleteAPIToken(w http.ResponseWriter, r *http.Request, u user) {
	owner := tokenOwner(u)
	if owner == "" {
		writeError(w, http.StatusForbidden, keyLoginRefused)
		return
	}
	name := r.PathValue("name")
	if !tokenName.MatchString(name) {
		writeError(w, http.StatusUnprocessableEntity, keyNameRule)
		return
	}
	if err := s.Accounts.DeleteToken(r.Context(), u.ticket, owner, name); err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "revoked an API token", "user", owner, "token", owner+"!"+name)
	w.WriteHeader(http.StatusNoContent)
}
