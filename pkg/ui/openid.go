package ui

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Lax, not Strict: the identity provider sends the browser back with a navigation from its own site.
const openIDCookie = "__Host-kubehenge-openid"

const openIDStateLifetime = 10 * time.Minute

const noPublicURL = "OpenID sign-in needs the public address. An administrator sets it with --public-url"

func (s *Server) redirectURL() (string, bool) {
	base := strings.TrimSuffix(s.PublicAddress(), "/")
	return base + "/api/openid/callback", base != ""
}

const movedToPublicURL = "moved"

func sameHost(a, b string) bool {
	trim := func(h string) string { return strings.TrimSuffix(strings.ToLower(h), ":443") }
	return trim(a) == trim(b)
}

func (s *Server) atPublicURL(w http.ResponseWriter, r *http.Request) bool {
	address := s.PublicAddress()
	public, err := url.Parse(address)
	if err != nil || public.Host == "" || sameHost(r.Host, public.Host) || r.URL.Query().Has(movedToPublicURL) {
		return false
	}
	q := r.URL.Query()
	q.Set(movedToPublicURL, "1")
	http.Redirect(w, r, strings.TrimSuffix(address, "/")+r.URL.Path+"?"+q.Encode(), http.StatusSeeOther) //nolint:gosec // the configured public address
	return true
}

func (s *Server) openIDStart(w http.ResponseWriter, r *http.Request) {
	redirect, ok := s.redirectURL()
	if !ok {
		openIDFailed(w, r, noPublicURL)
		return
	}
	if s.atPublicURL(w, r) {
		return
	}
	realm := r.URL.Query().Get("realm")
	realms, err := s.Accounts.Realms(r.Context())
	if err != nil {
		openIDFailed(w, r, "Proxmox VE did not answer")
		return
	}
	known := false
	for _, rm := range realms {
		known = known || (rm.Realm == realm && rm.Type == "openid")
	}
	if !known {
		openIDFailed(w, r, "no OpenID realm "+realm)
		return
	}
	authURL, err := s.Accounts.OpenIDAuthURL(r.Context(), realm, redirect)
	if err != nil {
		s.Log.ErrorContext(r.Context(), "openid auth-url", "realm", realm, "error", err)
		openIDFailed(w, r, "Proxmox VE could not start the sign-in")
		return
	}
	u, err := url.Parse(authURL)
	state := ""
	if err == nil {
		state = u.Query().Get("state")
	}
	if state == "" {
		openIDFailed(w, r, "the identity provider's address carries no state")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: openIDCookie, Value: stateDigest(state), Path: "/", MaxAge: int(openIDStateLifetime.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, authURL, http.StatusSeeOther) //nolint:gosec // Proxmox VE's answer for a configured realm, not the request's
}

func (s *Server) openIDCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	code, state := q.Get("code"), q.Get("state")
	cookie, err := r.Cookie(openIDCookie)
	http.SetCookie(w, &http.Cookie{Name: openIDCookie, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if err != nil || state == "" || code == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(stateDigest(state))) != 1 {
		openIDFailed(w, r, "this sign-in was started elsewhere. Sign in again")
		return
	}
	if q.Get("error") != "" {
		openIDFailed(w, r, "the identity provider refused: "+q.Get("error"))
		return
	}
	redirect, ok := s.redirectURL()
	if !ok {
		openIDFailed(w, r, noPublicURL)
		return
	}
	done, ok := s.limiter.reserve(count{key: "address:" + clientAddress(r), allowed: addressFailuresAllowed})
	if !ok {
		openIDFailed(w, r, "too many failed sign-ins. Try again later")
		return
	}
	ticket, err := s.Accounts.OpenIDLogin(r.Context(), code, state, redirect)
	done(err != nil)
	if err != nil {
		s.Log.InfoContext(r.Context(), "openid sign-in refused", "address", clientAddress(r), "error", err)
		openIDFailed(w, r, "sign-in through the identity provider failed")
		return
	}
	s.sessions.end(w, r)
	s.sessions.start(w, ticket, nil, false)
	s.Log.InfoContext(r.Context(), "signed in", "user", ticket.Username, "address", clientAddress(r), "via", "openid")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Proxmox VE's state holds characters a cookie value cannot.
func stateDigest(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

func openIDFailed(w http.ResponseWriter, r *http.Request, message string) {
	http.Redirect(w, r, "/?"+url.Values{"signin-error": {message}}.Encode(), http.StatusSeeOther)
}
