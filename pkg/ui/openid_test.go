package ui

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/oauth"
)

func get(t *testing.T, h *harness, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return getAt(t, h, "kubehenge.example", path, cookies...)
}

// getAt is get by the name the browser reached the interface at.
func getAt(t *testing.T, h *harness, host, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), "GET", "https://"+host+path, nil)
	req.RemoteAddr = "192.0.2.10:50000"
	for _, c := range cookies {
		req.Header.Add("Cookie", c.Name+"="+c.Value)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func cookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name && c.MaxAge >= 0 {
			return c
		}
	}
	return nil
}

func TestOpenIDSignIn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.PublicURL = "https://kubehenge.example"
	rec := get(t, h, "/api/openid/start?realm=sso")
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || loc.Host != "idp.example" || loc.Query().Get("state") != `"st-sso"` {
		t.Fatalf("start: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if loc.Query().Get("redirect_uri") != "https://kubehenge.example/api/openid/callback" {
		t.Fatalf("redirect URL %q", loc.Query().Get("redirect_uri"))
	}
	state := cookie(rec, openIDCookie)
	if state == nil || state.Value != stateDigest(`"st-sso"`) || !state.HttpOnly || !state.Secure || state.SameSite != http.SameSiteLaxMode {
		t.Fatalf("state cookie %+v", state)
	}
	st := url.QueryEscape(`"st-sso"`)

	// The state must be the one this browser started with.
	rec = get(t, h, "/api/openid/callback?code=good&state="+st)
	if !strings.Contains(rec.Header().Get("Location"), "signin-error=") || cookie(rec, sessionCookie) != nil {
		t.Fatalf("callback without the cookie: %s", rec.Header().Get("Location"))
	}
	rec = get(t, h, "/api/openid/callback?code=good&state="+url.QueryEscape(`"other"`), state)
	if !strings.Contains(rec.Header().Get("Location"), "signin-error=this") {
		t.Fatalf("another state: %s", rec.Header().Get("Location"))
	}
	rec = get(t, h, "/api/openid/callback?code=bad&state="+st, state)
	if !strings.Contains(rec.Header().Get("Location"), "signin-error=sign-in+through+the+identity+provider+failed") {
		t.Fatalf("bad code: %s", rec.Header().Get("Location"))
	}
	rec = get(t, h, "/api/openid/callback?code=good&state="+st, state)
	session := cookie(rec, sessionCookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || session == nil {
		t.Fatalf("callback: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	b := h.browser()
	b.cookie = session.Value
	rec = b.do("GET", "/api/session", "")
	if !strings.Contains(rec.Body.String(), `"user":"sso-user@sso"`) {
		t.Fatalf("session = %s", rec.Body)
	}
}

func TestOpenIDOnlyForOpenIDRealms(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, realm := range []string{"pve", "nope"} {
		rec := get(t, h, "/api/openid/start?realm="+realm)
		if !strings.Contains(rec.Header().Get("Location"), "signin-error=") {
			t.Errorf("%s: %s", realm, rec.Header().Get("Location"))
		}
	}
}

// The Host header is the client's to choose, so without a public address there is nowhere the
// identity provider's code may safely go.
func TestOpenIDNeedsThePublicURL(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := get(t, h, "/api/openid/start?realm=sso")
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "signin-error=OpenID+sign-in+needs+the+public+address") || cookie(rec, openIDCookie) != nil {
		t.Fatalf("start without a public address: %s", loc)
	}
	h.server.PublicURL = "https://kubehenge.example"
	state := cookie(get(t, h, "/api/openid/start?realm=sso"), openIDCookie)
	h.server.PublicURL = ""
	rec = get(t, h, "/api/openid/callback?code=good&state="+url.QueryEscape(`"st-sso"`), state)
	if !strings.Contains(rec.Header().Get("Location"), "signin-error=OpenID") || cookie(rec, sessionCookie) != nil {
		t.Fatalf("callback without a public address: %s", rec.Header().Get("Location"))
	}
}

func TestOpenIDUsesThePublicURL(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.PublicURL = "https://k8s.example.org/"
	rec := getAt(t, h, "k8s.example.org", "/api/openid/start?realm=sso")
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if loc.Query().Get("redirect_uri") != "https://k8s.example.org/api/openid/callback" {
		t.Fatalf("redirect URL %q", loc.Query().Get("redirect_uri"))
	}
}

// The identity provider returns to the public address, and the state cookie is host-only, so a
// sign-in started under another name would come back to a host without its cookie. The start
// moves the browser to the public address first, whatever Host it names.
func TestOpenIDFromAnotherNameStartsAtThePublicURL(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.PublicURL = "https://kubehenge.example"
	for _, host := range []string{"192.0.2.40", "kubehenge", "kubehenge.example:8443", "evil.example"} {
		rec := getAt(t, h, host, "/api/openid/start?realm=sso")
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "https://kubehenge.example/api/openid/start?moved=1&realm=sso" || cookie(rec, openIDCookie) != nil {
			t.Errorf("from %s: %d %s, cookie %v", host, rec.Code, rec.Header().Get("Location"), cookie(rec, openIDCookie))
		}
	}

	// The public name itself, in any case and with its default port, starts the sign-in.
	for _, host := range []string{"kubehenge.example", "KubeHenge.Example", "kubehenge.example:443"} {
		rec := getAt(t, h, host, "/api/openid/start?realm=sso")
		if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "https://idp.example") || cookie(rec, openIDCookie) == nil {
			t.Errorf("from %s: %d %s", host, rec.Code, loc)
		}
	}

	// A public address with a port is compared with it.
	h.server.PublicURL = "https://kubehenge.example:8443"
	rec := getAt(t, h, "kubehenge.example", "/api/openid/start?realm=sso")
	if rec.Header().Get("Location") != "https://kubehenge.example:8443/api/openid/start?moved=1&realm=sso" {
		t.Errorf("without the port: %s", rec.Header().Get("Location"))
	}

	// A proxy that rewrites the Host header cannot make the browser go round: a start that was
	// moved once goes on whatever Host it arrives with.
	rec = getAt(t, h, "192.0.2.40", "/api/openid/start?moved=1&realm=sso")
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "https://idp.example") {
		t.Errorf("a start already moved: %s", loc)
	}
}

func cleared(rec *httptest.ResponseRecorder, name string) bool {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name && c.MaxAge < 0 {
			return true
		}
	}
	return false
}

func TestOpenIDReturnsToTheWaitingPage(t *testing.T) {
	t.Parallel()
	consent := oauth.ConsentPath + "?request=" + rand.Text()
	for to, failed := range map[string]string{
		"/assistants":      "/assistants?signin-error=",
		"/approvals":       "/approvals?signin-error=",
		"/approvals/a_B-1": "/approvals/a_B-1?signin-error=",
		consent:            consent + "&signin-error=",
	} {
		h := newHarness(t)
		h.server.PublicURL = "https://kubehenge.example"
		start := "/api/openid/start?realm=sso&return=" + url.QueryEscape(to)
		rec := get(t, h, start)
		state, back := cookie(rec, openIDCookie), cookie(rec, openIDReturnCookie)
		if state == nil || back == nil || back.Value != to {
			t.Fatalf("%s: cookies %+v %+v", to, state, back)
		}
		if !back.HttpOnly || !back.Secure || back.SameSite != state.SameSite || back.Path != state.Path || back.MaxAge != state.MaxAge {
			t.Errorf("%s: return cookie %+v, state cookie %+v", to, back, state)
		}
		st := url.QueryEscape(`"st-sso"`)
		rec = get(t, h, "/api/openid/callback?code=bad&state="+st, state, back)
		if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, failed) || !cleared(rec, openIDReturnCookie) {
			t.Errorf("%s: failed callback %s", to, loc)
		}
		rec = get(t, h, "/api/openid/callback?code=good&state="+st, state, back)
		if loc := rec.Header().Get("Location"); loc != to || !cleared(rec, openIDReturnCookie) {
			t.Errorf("%s: callback %s", to, loc)
		}
		rec = get(t, h, "/api/openid/start?realm=nope&return="+url.QueryEscape(to))
		if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, failed) {
			t.Errorf("%s: failed start %s", to, loc)
		}
	}
}

func TestOpenIDNeverRedirectsElsewhere(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.PublicURL = "https://kubehenge.example"
	id := rand.Text()
	consent := oauth.ConsentPath + "?request=" + id
	// Each is the query as sent, so the encoded forms arrive as written.
	queries := slices.Grow([]string{""}, 32)
	for _, to := range []string{
		"https://evil.example/assistants",
		"https:evil.example",
		"javascript:alert(1)",
		"//evil.example",
		"//evil.example/assistants",
		"///evil.example",
		`/\evil.example`,
		`\\evil.example`,
		"/\t/evil.example",
		"/assistants/../../evil",
		"/assistants/",
		"/assistantsx",
		"/assistants?next=//evil.example",
		"/assistants#//evil.example",
		"/assistants\n",
		"/assistants/consent",
		"/assistants/consent?request=",
		"/assistants/consent?request=short",
		consent + "&next=//evil.example",
		consent + "A",
		oauth.ConsentPath + "?request=" + strings.ToLower(id),
		"%2Fassistants",
		"%2F%2Fevil.example",
	} {
		queries = append(queries, "&return="+url.QueryEscape(to))
	}
	queries = append(queries, "&return=%2F%2Fevil.example", "&return=%5C%5Cevil.example", "&return=%252F%252Fevil.example", "&return=%25252Fassistants")
	st := url.QueryEscape(`"st-sso"`)
	for _, q := range queries {
		rec := get(t, h, "/api/openid/start?realm=sso"+q)
		state, back := cookie(rec, openIDCookie), cookie(rec, openIDReturnCookie)
		if state == nil || back == nil || back.Value != "/" {
			t.Fatalf("%q: cookies %+v %+v", q, state, back)
		}
		rec = get(t, h, "/api/openid/callback?code=good&state="+st, state, back)
		if loc := rec.Header().Get("Location"); loc != "/" {
			t.Errorf("%q: callback %s", q, loc)
		}
		rec = get(t, h, "/api/openid/start?realm=nope"+q)
		if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/?signin-error=") {
			t.Errorf("%q: failed start %s", q, loc)
		}
	}

	// A return cookie this server did not write is checked again.
	state := cookie(get(t, h, "/api/openid/start?realm=sso"), openIDCookie)
	for _, forged := range []string{"//evil.example", "https://evil.example", "%2F%2Fevil.example"} {
		rec := get(t, h, "/api/openid/callback?code=good&state="+st, state, &http.Cookie{Name: openIDReturnCookie, Value: forged, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		if loc := rec.Header().Get("Location"); loc != "/" {
			t.Errorf("cookie %s: %s", forged, loc)
		}
	}
}

func TestOpenIDRefusalAtTheProviderIsNamed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.PublicURL = "https://kubehenge.example"
	state := cookie(get(t, h, "/api/openid/start?realm=sso"), openIDCookie)
	st := url.QueryEscape(`"st-sso"`)
	rec := get(t, h, "/api/openid/callback?error=access_denied&state="+st, state)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "signin-error=the+identity+provider+refused%3A+access_denied") {
		t.Errorf("a cancelled sign-in: %s", loc)
	}
	rec = get(t, h, "/api/openid/callback?error=access_denied&state="+st)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "signin-error=this+sign-in") {
		t.Errorf("a refusal without the cookie: %s", loc)
	}
}

func TestAProxmoxOutageCountsAsNoWrongOpenIDSignIn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.PublicURL = "https://kubehenge.example"
	state := cookie(get(t, h, "/api/openid/start?realm=sso"), openIDCookie)
	st := url.QueryEscape(`"st-sso"`)
	for range addressFailuresAllowed + 1 {
		get(t, h, "/api/openid/callback?code=outage&state="+st, state)
	}
	rec := get(t, h, "/api/openid/callback?code=good&state="+st, state)
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("after an outage: %s", loc)
	}
}
