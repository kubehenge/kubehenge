package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	public   = "https://kubehenge.example.org"
	callback = "http://127.0.0.1:1234/callback"
	verifier = "abcdefghijklmnopqrstuvwxyz0123456789-._~ABCDEFG"
)

type store struct {
	mu     sync.Mutex
	grants map[string]*Grant
	ends   time.Time
	down   error
	broken error
	refuse error
	made   int
	now    func() time.Time
	born   map[string]time.Time
	// stuck fails End, unsure is what Save answers after keeping the tokens.
	stuck  error
	unsure error
}

func (m *store) Ready(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.down
}

func (m *store) Make(context.Context, Client, json.RawMessage) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refuse != nil {
		return "", m.refuse
	}
	m.made++
	id := "g." + strconv.Itoa(m.made)
	m.grants[id] = &Grant{Ends: m.ends}
	m.born[id] = m.now()
	return id, m.unsure
}

func (m *store) EndUnused(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stuck != nil {
		return m.stuck
	}
	maps.DeleteFunc(m.grants, func(id string, g *Grant) bool { return g.Tokens == Tokens{} && m.born[id].Before(before) })
	return nil
}

func (m *store) Grant(_ context.Context, id string) (Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.broken != nil {
		return Grant{}, m.broken
	}
	g, ok := m.grants[id]
	if !ok {
		return Grant{}, ErrNoGrant
	}
	return *g, nil
}

func (m *store) Save(_ context.Context, id string, tokens *Tokens) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return ErrNoGrant
	}
	g.Tokens = *tokens
	return m.unsure
}

func (m *store) End(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stuck != nil {
		return m.stuck
	}
	delete(m.grants, id)
	return nil
}

func (m *store) ProofKey(_ context.Context, hashed [sha256.Size]byte) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.broken != nil {
		return nil, m.broken
	}
	for _, g := range m.grants {
		h, err := base64.RawURLEncoding.DecodeString(g.Tokens.Access)
		if err == nil && sha256.Sum256(h) == hashed {
			return h, nil
		}
	}
	return nil, nil
}

// signedOut reports whether every grant stays, without tokens.
func (m *store) signedOut() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.grants {
		if g.Tokens.Refresh != "" || g.Tokens.Access != "" {
			return false
		}
	}
	return len(m.grants) > 0
}

func (m *store) live() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.grants) > 0
}

type rig struct {
	t      *testing.T
	s      *Server
	store  *store
	now    time.Time
	public string
	from   string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	r := &rig{t: t, now: start, public: public, from: "192.0.2.1", store: &store{grants: map[string]*Grant{}, born: map[string]time.Time{}, ends: start.Add(365 * 24 * time.Hour)}}
	r.store.now = func() time.Time { return r.now }
	s, err := New(&Config{
		Public: func() string { return r.public }, Key: make([]byte, 32), Store: r.store,
		Now:     func() time.Time { return r.now },
		Address: func(*http.Request) string { return r.from },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.s = s
	return r
}

// restart replaces the server with a new one on the same store and key.
func (r *rig) restart() {
	r.t.Helper()
	s, err := New(&r.s.config)
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
}

func (r *rig) do(method, target, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(r.t.Context(), method, target, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	r.s.ServeHTTP(w, req)
	return w
}

func (r *rig) post(path string, form url.Values) *httptest.ResponseRecorder {
	return r.do(http.MethodPost, path, "application/x-www-form-urlencoded", form.Encode())
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	m := map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body, err)
	}
	return m
}

func text(m map[string]any, key string) string {
	v, ok := m[key].(string)
	if !ok {
		return ""
	}
	return v
}

func (r *rig) wantError(w *httptest.ResponseRecorder, status int, code string) {
	r.t.Helper()
	if w.Code != status || text(decode(r.t, w), "error") != code {
		r.t.Errorf("got %d %s, want %d %s", w.Code, w.Body, status, code)
	}
}

func (r *rig) register(redirects ...string) string {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"client_name": "Test", "redirect_uris": redirects})
	if err != nil {
		r.t.Fatal(err)
	}
	w := r.do(http.MethodPost, registerPath, "application/json", string(body))
	if w.Code != http.StatusCreated {
		r.t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	return text(decode(r.t, w), "client_id")
}

func challenge() string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func authorisation(client, redirect string) url.Values {
	return url.Values{
		"client_id": {client}, "redirect_uri": {redirect}, "response_type": {"code"}, "state": {"xyz"},
		"code_challenge": {challenge()}, "code_challenge_method": {"S256"}, "resource": {public + "/mcp"},
	}
}

func (r *rig) authorise(q url.Values) *httptest.ResponseRecorder {
	return r.do(http.MethodGet, authorisationPath+"?"+q.Encode(), "", "")
}

func location(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func (r *rig) requestID(client, redirect string) string {
	r.t.Helper()
	w := r.authorise(authorisation(client, redirect))
	to := w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(to, public+ConsentPath+"?") {
		r.t.Fatalf("authorise: %d %s %s", w.Code, to, w.Body)
	}
	return location(r.t, to).Get("request")
}

// consent runs a request up to its code.
func (r *rig) consent(client, redirect string) url.Values {
	r.t.Helper()
	id := r.requestID(client, redirect)
	if _, err := r.s.Pending(id, "me@pve"); err != nil {
		r.t.Fatal(err)
	}
	to, err := r.s.Finish(r.t.Context(), id, "me@pve", true, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	q := location(r.t, to)
	if !strings.HasPrefix(to, redirect+"?") || q.Get("state") != "xyz" || q.Get("iss") != public {
		r.t.Fatalf("redirected to %s", to)
	}
	return url.Values{
		"grant_type": {grantCode}, "code": {q.Get("code")}, "client_id": {client},
		"redirect_uri": {redirect}, "code_verifier": {verifier},
	}
}

func refreshForm(client, token string) url.Values {
	return url.Values{"grant_type": {grantRefresh}, "client_id": {client}, "refresh_token": {token}}
}

// signIn runs a whole round and returns the client and its tokens.
func (r *rig) signIn() (string, map[string]any) {
	r.t.Helper()
	client := r.register(callback)
	w := r.post(tokenPath, r.consent(client, callback))
	if w.Code != http.StatusOK {
		r.t.Fatalf("token: %d %s", w.Code, w.Body)
	}
	return client, decode(r.t, w)
}

func (r *rig) wantAccess(token string, want error) {
	r.t.Helper()
	if _, err := r.s.Access(r.t.Context(), token); !errors.Is(err, want) {
		r.t.Errorf("access: %v, want %v", err, want)
	}
}

func TestFullRoundWithAChangedPort(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register("http://127.0.0.1/callback")
	exchange := r.consent(client, "http://127.0.0.1:50999/callback")
	w := r.post(tokenPath, exchange)
	tokens := decode(t, w)
	if w.Code != http.StatusOK || text(tokens, "token_type") != "Bearer" || tokens["expires_in"] != 3600.0 ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("token: %d %s", w.Code, w.Body)
	}
	if id, err := r.s.Access(t.Context(), text(tokens, "access_token")); err != nil || id != "g.1" {
		t.Fatalf("access: %q %v", id, err)
	}
	kept := r.store.grants["g.1"].Tokens
	if kept.Access != hash(text(tokens, "access_token")) || kept.Refresh != hash(text(tokens, "refresh_token")) {
		t.Error("a token is kept in the clear")
	}
	w = r.post(tokenPath, refreshForm(client, text(tokens, "refresh_token")))
	next := decode(t, w)
	if w.Code != http.StatusOK || next["refresh_token"] == tokens["refresh_token"] {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	r.wantAccess(text(tokens, "access_token"), ErrInvalidToken)
	r.wantAccess(text(next, "access_token"), nil)
}

func TestMetadata(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, path := range []string{resourceMetadata, resourceMetadata + "/mcp"} {
		m := decode(t, r.do(http.MethodGet, path, "", ""))
		if m["resource"] != public+"/mcp" {
			t.Errorf("%s: %v", path, m)
		}
	}
	m := decode(t, r.do(http.MethodGet, "https://evil.example"+serverMetadata, "", ""))
	named, ok := m["authorization_response_iss_parameter_supported"].(bool)
	if !ok || !named || m["issuer"] != public || m["token_endpoint"] != public+tokenPath {
		t.Errorf("metadata: %v", m)
	}
	for _, path := range []string{"/.well-known/openid-configuration", "/oauth/other", serverMetadata + "/mcp"} {
		if code := r.do(http.MethodGet, path, "", "").Code; code != http.StatusNotFound {
			t.Errorf("%s: %d", path, code)
		}
	}
	r.public = ""
	if code := r.do(http.MethodGet, serverMetadata, "", "").Code; code != http.StatusNotFound {
		t.Errorf("without a public address: %d", code)
	}
}

func TestChangedRegistrationIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	if _, ok := r.s.client(client); !ok {
		t.Fatal("the client's own ID is refused")
	}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_."
	for i := range len(client) {
		for _, c := range alphabet {
			changed := client[:i] + string(c) + client[i+1:]
			if _, ok := r.s.client(changed); ok && changed != client {
				t.Fatalf("accepted with %q at %d", c, i)
			}
		}
	}
	if w := r.authorise(authorisation(client+"A", callback)); w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
		t.Errorf("authorise: %d %s", w.Code, w.Body)
	}
}

func TestRegistrationRefusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, redirect := range []string{
		"https://example.org/callback", "http://example.org/callback", "http://127.0.0.2/cb", "http://localhost.evil.com/cb",
		"http://a@localhost/cb", "http://localhost/cb#x", "https://vscode.dev:8443/redirect", "https://localhost/cb", "cursor://cb",
		"https://vscode.dev", "https://vscode.dev/other", "https://insiders.vscode.dev/redirect/x",
	} {
		body := `{"redirect_uris":["` + redirect + `"]}`
		r.wantError(r.do(http.MethodPost, registerPath, "application/json", body), http.StatusBadRequest, "invalid_redirect_uri")
	}
	r.wantError(r.do(http.MethodPost, registerPath, "application/json", "{"), http.StatusBadRequest, "invalid_client_metadata")
	large := `{"client_name":"` + strings.Repeat("a", maxBody) + `"}`
	r.wantError(r.do(http.MethodPost, registerPath, "application/json", large), http.StatusRequestEntityTooLarge, "invalid_client_metadata")
	other := `{"redirect_uris":["http://[::1]/cb"],"grant_types":["client_credentials"]}`
	r.wantError(r.do(http.MethodPost, registerPath, "application/json", other), http.StatusBadRequest, "invalid_client_metadata")
	trailing := `{"redirect_uris":["http://[::1]/cb"]} {}`
	r.wantError(r.do(http.MethodPost, registerPath, "application/json", trailing), http.StatusBadRequest, "invalid_client_metadata")
}

func TestRegistrationKeepsSupportedRedirects(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	post := func(redirects ...string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{"redirect_uris": redirects})
		if err != nil {
			t.Fatal(err)
		}
		return r.do(http.MethodPost, registerPath, "application/json", string(body))
	}
	long := callback + strings.Repeat("a", maxRedirect)
	w := post("cursor://cb", callback, "https://www.cursor.com/cb", long, "http://localhost/cb")
	if got := fmt.Sprint(decode(t, w)["redirect_uris"]); w.Code != http.StatusCreated || got != "["+callback+" http://localhost/cb]" {
		t.Errorf("%d %s", w.Code, got)
	}
	r.wantError(post(long), http.StatusBadRequest, "invalid_redirect_uri")
	r.wantError(post(slices.Repeat([]string{callback}, maxRedirects+1)...), http.StatusBadRequest, "invalid_redirect_uri")
}

func TestClientNameIsCleaned(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	// The bytes are a line separator, a no-break space, a zero width space and a direction override.
	for name, want := range map[string]string{
		"Claude\nVerified\xe2\x80\xa8by\xc2\xa0us": "Claude Verified by us",
		"\tCl\xe2\x80\x8ba\xe2\x80\xaeude\x00\n":   "Claude",
		strings.Repeat("e", maxName+50):            strings.Repeat("e", maxName),
	} {
		body, err := json.Marshal(map[string]any{"client_name": name, "redirect_uris": []string{callback}})
		if err != nil {
			t.Fatal(err)
		}
		w := r.do(http.MethodPost, registerPath, "application/json", string(body))
		if got := text(decode(t, w), "client_name"); w.Code != http.StatusCreated || got != want {
			t.Errorf("%q: %d %q", name, w.Code, got)
		}
	}
}

func TestPublicAddressWithExtrasIsNotSet(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, address := range []string{"https://u:p@kube.example.org", public + "?x=1", public + "?", public + "#x", public + "#"} {
		r.public = address
		if code := r.do(http.MethodGet, serverMetadata, "", "").Code; code != http.StatusNotFound {
			t.Errorf("%s: %d", address, code)
		}
	}
}

func TestAnswerReplacesRegisteredParameters(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	redirect := callback + "?code=a&state=b&iss=c&keep=1"
	id := r.requestID(r.register(redirect), redirect)
	to, err := r.s.Finish(t.Context(), id, "me@pve", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := location(t, to)
	if len(q["code"]) != 1 || !strings.HasPrefix(q.Get("code"), codePrefix) || !slices.Equal(q["state"], []string{"xyz"}) ||
		!slices.Equal(q["iss"], []string{public}) || q.Get("keep") != "1" {
		t.Errorf("%s", to)
	}
}

func TestRepeatedResource(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	q := authorisation(client, callback)
	q.Add("resource", public+"/mcp")
	if to := r.authorise(q).Header().Get("Location"); !strings.Contains(to, "request=") {
		t.Errorf("the same twice: %s", to)
	}
	exchange := r.consent(client, callback)
	exchange["resource"] = []string{public + "/mcp", public + "/api"}
	r.wantError(r.post(tokenPath, exchange), http.StatusBadRequest, "invalid_target")
	exchange["resource"] = []string{public + "/mcp", public + "/mcp"}
	if w := r.post(tokenPath, exchange); w.Code != http.StatusOK {
		t.Errorf("the same twice: %d %s", w.Code, w.Body)
	}
}

func TestOneAddressCannotFillThePendingRequests(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	full := func() bool {
		return location(t, r.authorise(authorisation(client, callback)).Header().Get("Location")).Get("error") == "temporarily_unavailable"
	}
	open := func() {
		if _, err := r.s.Pending(r.requestID(client, callback), "me@pve"); err != nil {
			t.Fatal(err)
		}
	}
	for range maxPerAddress {
		open()
	}
	if !full() {
		t.Error("one address opened more than its share")
	}
	for i := range maxPending - maxPerAddress {
		r.from = strconv.Itoa(i)
		open()
	}
	r.from = "another"
	if !full() {
		t.Error("more than maxPending wait")
	}
}

// waits tells whether a request still waits, without opening it.
func (r *rig) waits(id string) bool {
	_, ok := r.s.pending[id]
	return ok
}

func TestFullAddressDropsItsOldestUnopenedRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	next := func() string {
		r.now = r.now.Add(time.Second)
		return r.requestID(client, callback)
	}
	r.from = "other"
	others := next()
	r.from = "mine"
	ids := make([]string, maxPerAddress)
	for i := range ids {
		ids[i] = next()
	}
	if _, err := r.s.Pending(ids[0], "me@pve"); err != nil {
		t.Fatal(err)
	}
	next()
	if !r.waits(ids[0]) || r.waits(ids[1]) || !r.waits(ids[2]) || !r.waits(others) {
		t.Error("not the oldest unopened request of the address was dropped")
	}
}

func TestFullServerDropsTheOldestUnopenedRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	ids := make([]string, maxPending)
	for i := range ids {
		r.now = r.now.Add(time.Second)
		r.from = strconv.Itoa(i)
		ids[i] = r.requestID(client, callback)
	}
	if _, err := r.s.Pending(ids[0], "me@pve"); err != nil {
		t.Fatal(err)
	}
	r.from = "2"
	r.requestID(client, callback)
	if !r.waits(ids[1]) || r.waits(ids[2]) {
		t.Error("the sender's own request was not dropped first")
	}
	r.from = "another"
	r.requestID(client, callback)
	if !r.waits(ids[0]) || r.waits(ids[1]) {
		t.Error("not the oldest unopened request was dropped")
	}
}

func TestVSCodeConsentShowsTheOnwardAddress(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const redirect = "https://vscode.dev/redirect"
	client := r.register(redirect)
	for state, want := range map[string]Request{
		"vscode://publisher.extension/cb?nonce=1": {Onward: "vscode://publisher.extension"},
		"http://127.0.0.1:5000/cb":                {Onward: "http://127.0.0.1:5000", Loopback: true},
		"https://LOCALHOST/cb":                    {Onward: "https://LOCALHOST", Loopback: true},
	} {
		q := authorisation(client, redirect)
		q.Set("state", state)
		id := location(t, r.authorise(q).Header().Get("Location")).Get("request")
		want.ID, want.ClientID, want.Name, want.Host = id, client, "Test", "vscode.dev"
		if shown, err := r.s.Pending(id, "me@pve"); err != nil || shown != want {
			t.Errorf("%s: %+v %v", state, shown, err)
		}
	}
	for _, state := range []string{"", "xyz", "/cb", "mailto:a@b", "http://a@127.0.0.1/cb", "http://[::1/cb"} {
		q := authorisation(client, redirect)
		q.Set("state", state)
		if w := r.authorise(q); w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Errorf("%q: %d %s", state, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestLostCodeEndsItsGrantAfterARestart(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.signIn()
	r.consent(r.register(callback), callback)
	r.restart()
	r.s.Tidy(t.Context())
	if len(r.store.grants) != 2 {
		t.Fatalf("a new grant was ended: %d left", len(r.store.grants))
	}
	r.now = r.now.Add(unusedLifetime + time.Second)
	r.s.Tidy(t.Context())
	if _, ok := r.store.grants["g.1"]; !ok || len(r.store.grants) != 1 {
		t.Errorf("%d grants left", len(r.store.grants))
	}
}

func TestUnrecordedGrantIsMade(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.store.unsure = fmt.Errorf("counter: %w", ErrUnrecorded)
	r.signIn()
}

func TestRedirects(t *testing.T) {
	t.Parallel()
	reg := registration{Redirects: []string{
		"http://localhost/callback", "http://[::1]:80/cb", "https://vscode.dev/redirect", "https://insiders.vscode.dev/redirect",
	}}
	for redirect, want := range map[string]bool{
		"http://localhost:8080/callback": true, "http://[::1]:9/cb": true, "https://vscode.dev/redirect": true,
		"https://insiders.vscode.dev/redirect": true, "http://127.0.0.1:8080/callback": false,
		"http://localhost/callback/": false, "http://localhost/callback?a=1": false, "https://vscode.dev/other": false,
		"https://vscode.dev:443/redirect": false, "http://vscode.dev/redirect": false,
	} {
		if registered(reg, redirect) != want {
			t.Errorf("%s: %t", redirect, !want)
		}
	}
}

func TestChatGPTsAddressPerConnector(t *testing.T) {
	t.Parallel()
	const connector = "https://chatgpt.com/connector/oauth/Ab_1-x"
	if !registered(registration{Redirects: []string{connector}}, connector) || knownClient(connector) != "ChatGPT" {
		t.Error("the connector's address is not ChatGPT's")
	}
	for _, miss := range []string{
		"https://evil.com/connector/oauth/x", "https://chatgpt.com.evil.com/connector/oauth/x", "https://chatgpt.com:8443/connector/oauth/x",
		"https://chatgpt.com/connector/oauth/", "https://chatgpt.com/connector/oauth/x/y", "https://chatgpt.com/connector/oauth/..",
		"https://chatgpt.com/connector/oauth/x.y", "https://chatgpt.com/connector/oauth/%2e%2e", "https://chatgpt.com/connector/oauth/x?a=1",
		"https://chatgpt.com/connector/oauth/x#a", "http://chatgpt.com/connector/oauth/x", "https://u@chatgpt.com/connector/oauth/x",
	} {
		if allowedRedirect(miss) || knownClient(miss) != "" {
			t.Errorf("%s passes", miss)
		}
	}
}

func TestAuthorisationRefusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	for _, redirect := range []string{"http://127.0.0.1/other", "https://evil.example/cb"} {
		if w := r.authorise(authorisation(client, redirect)); w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Errorf("%s: %d", redirect, w.Code)
		}
	}
	for _, c := range []struct{ key, value, code string }{
		{"response_type", "token", "unsupported_response_type"},
		{"response_type", "", "invalid_request"},
		{"code_challenge_method", "plain", "invalid_request"},
		{"code_challenge", "short", "invalid_request"},
		{"resource", public + "/api", "invalid_target"},
		{"resource", "https://evil.example/mcp", "invalid_target"},
	} {
		q := authorisation(client, callback)
		q.Set(c.key, c.value)
		got := location(t, r.authorise(q).Header().Get("Location"))
		if got.Get("error") != c.code || got.Get("state") != "xyz" || got.Get("iss") != public {
			t.Errorf("%s=%s: %v", c.key, c.value, got)
		}
	}
	q := authorisation(client, callback)
	q.Set("resource", "https://KUBEHENGE.example.org/mcp")
	if to := r.authorise(q).Header().Get("Location"); !strings.Contains(to, "request=") {
		t.Errorf("capitals: %s", to)
	}
}

func TestPendingRequests(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	id := r.requestID(client, callback)
	shown, err := r.s.Pending(id, "me@pve")
	if err != nil || shown != (Request{ID: id, ClientID: client, Name: "Test", Host: "127.0.0.1:1234", Loopback: true}) {
		t.Fatalf("%+v %v", shown, err)
	}
	if _, err = r.s.Pending(id, "you@pve"); !errors.Is(err, ErrNoRequest) {
		t.Errorf("another viewer: %v", err)
	}
	r.store.refuse = errors.New("wrong password")
	if _, err = r.s.Finish(t.Context(), id, "me@pve", true, nil); !errors.Is(err, r.store.refuse) {
		t.Errorf("refused: %v", err)
	}
	to, err := r.s.Finish(t.Context(), id, "me@pve", false, nil)
	if err != nil || location(t, to).Get("error") != "access_denied" || location(t, to).Get("iss") != public {
		t.Errorf("denied: %s %v", to, err)
	}
	if _, err := r.s.Finish(t.Context(), id, "me@pve", false, nil); !errors.Is(err, ErrNoRequest) {
		t.Errorf("decided twice: %v", err)
	}
	r.now = r.now.Add(pendingLifetime)
	id = r.requestID(client, callback)
	r.now = r.now.Add(pendingLifetime)
	if _, err := r.s.Pending(id, "me@pve"); !errors.Is(err, ErrNoRequest) {
		t.Errorf("expired: %v", err)
	}
}

func TestTokenRefusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	exchange := r.consent(client, callback)
	for _, c := range []struct{ key, value, code string }{
		{"code", "khx_other", "invalid_grant"},
		{"code_verifier", strings.Repeat("b", 43), "invalid_grant"},
		{"code_verifier", "short", "invalid_request"},
		{"redirect_uri", "http://127.0.0.1:1/callback", "invalid_grant"},
		{"client_id", r.register("http://localhost/x"), "invalid_grant"},
		{"client_id", "khc_no", "invalid_client"},
		{"resource", public, "invalid_target"},
		{"grant_type", "password", "unsupported_grant_type"},
		{"grant_type", "", "invalid_request"},
	} {
		form := maps.Clone(exchange)
		form.Set(c.key, c.value)
		r.wantError(r.post(tokenPath, form), http.StatusBadRequest, c.code)
	}
	r.wantError(r.do(http.MethodPost, tokenPath, "application/json", "{}"), http.StatusBadRequest, "invalid_request")
	r.wantError(r.post(tokenPath, url.Values{"x": {strings.Repeat("a", maxBody)}}), http.StatusRequestEntityTooLarge, "invalid_request")
	r.now = r.now.Add(codeLifetime)
	r.wantError(r.post(tokenPath, exchange), http.StatusBadRequest, "invalid_grant")
}

func TestCodeUsedAgainSignsOut(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	exchange := r.consent(r.register(callback), callback)
	if w := r.post(tokenPath, exchange); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	r.wantError(r.post(tokenPath, exchange), http.StatusBadRequest, "invalid_grant")
	if !r.store.signedOut() {
		t.Error("not signed out")
	}
}

func TestUnexchangedCodeEndsItsGrant(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	exchange := r.consent(client, callback)
	r.now = r.now.Add(codeLifetime)
	r.store.stuck = errors.New("no quorum")
	r.wantError(r.post(tokenPath, exchange), http.StatusBadRequest, "invalid_grant")
	if !r.store.live() {
		t.Fatal("the store failed to end it")
	}
	r.store.stuck = nil
	r.wantError(r.post(tokenPath, exchange), http.StatusBadRequest, "invalid_grant")
	if r.store.live() {
		t.Error("the grant lives on")
	}

	r.consent(client, callback)
	r.now = r.now.Add(codeLifetime)
	r.consent(client, callback)
	if len(r.store.grants) != 1 {
		t.Errorf("after the next consent: %d grants", len(r.store.grants))
	}
}

func TestCodeUsedAgainAfterItRanOutSignsOut(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client := r.register(callback)
	exchange := r.consent(client, callback)
	if w := r.post(tokenPath, exchange); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	r.now = r.now.Add(2 * codeLifetime)
	r.wantError(r.post(tokenPath, exchange), http.StatusBadRequest, "invalid_grant")
	if !r.store.signedOut() {
		t.Error("not signed out")
	}
}

func TestUnrecordedSaveIsSuccess(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.store.unsure = fmt.Errorf("counter: %w", ErrUnrecorded)
	client, tokens := r.signIn()
	w := r.post(tokenPath, refreshForm(client, text(tokens, "refresh_token")))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.wantAccess(text(decode(t, w), "access_token"), nil)
}

// race sends one form fifty times at once and returns the bodies of those that got tokens.
func (r *rig) race(form url.Values) []string {
	var wg sync.WaitGroup
	answers := make([]*httptest.ResponseRecorder, 50)
	for i := range answers {
		wg.Go(func() { answers[i] = r.post(tokenPath, form) })
	}
	wg.Wait()
	var won []string
	for _, w := range answers {
		if w.Code == http.StatusOK {
			won = append(won, w.Body.String())
		}
	}
	return won
}

func TestOneWinner(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if n := len(r.race(r.consent(r.register(callback), callback))); n != 1 {
		t.Errorf("code: %d winners", n)
	}
	client, tokens := r.signIn()
	won := r.race(refreshForm(client, text(tokens, "refresh_token")))
	if len(won) != 50 || len(slices.Compact(won)) != 1 {
		t.Errorf("refresh token: %d answers, not one pair for all", len(won))
	}
}

func TestRefreshReuse(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client, tokens := r.signIn()
	first := refreshForm(client, text(tokens, "refresh_token"))
	w := r.post(tokenPath, first)
	if w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	pair := decode(t, w)
	r.now = r.now.Add(refreshGrace - time.Second)
	r.restart()
	again := decode(t, r.post(tokenPath, first))
	if again["access_token"] != pair["access_token"] || again["refresh_token"] != pair["refresh_token"] ||
		again["expires_in"] != (accessLifetime-refreshGrace+time.Second).Seconds() {
		t.Fatalf("within the grace: %v, want %v", again, pair)
	}
	r.wantAccess(text(pair, "access_token"), nil)
	r.wantError(r.post(tokenPath, refreshForm(client, "khr_Zy4x.a.b")), http.StatusBadRequest, "invalid_grant")
	if !r.store.live() {
		t.Fatal("ended within the grace")
	}
	r.now = r.now.Add(time.Second)
	r.wantError(r.post(tokenPath, first), http.StatusBadRequest, "invalid_grant")
	if !r.store.signedOut() {
		t.Error("not signed out")
	}

	client, tokens = r.signIn()
	first = refreshForm(client, text(tokens, "refresh_token"))
	next := decode(t, r.post(tokenPath, first))
	r.post(tokenPath, refreshForm(client, text(next, "refresh_token")))
	r.wantError(r.post(tokenPath, first), http.StatusBadRequest, "invalid_grant")
	if !r.store.signedOut() {
		t.Error("the token before last left the tokens alive")
	}
}

func TestLifetimes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client, tokens := r.signIn()
	r.now = r.now.Add(accessLifetime)
	r.wantAccess(text(tokens, "access_token"), ErrInvalidToken)
	r.now = r.now.Add(200 * 24 * time.Hour)
	w := r.post(tokenPath, refreshForm(client, text(tokens, "refresh_token")))
	if w.Code != http.StatusOK {
		t.Fatalf("unused for 200 days: %d %s", w.Code, w.Body)
	}
	tokens = decode(t, w)
	r.now = r.store.ends
	r.wantAccess(text(tokens, "access_token"), ErrInvalidToken)
	r.wantError(r.post(tokenPath, refreshForm(client, text(tokens, "refresh_token"))), http.StatusBadRequest, "invalid_grant")
}

func TestRevocation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"access_token", "refresh_token"} {
		r := newRig(t)
		client, tokens := r.signIn()
		other := r.register("http://localhost/x")
		form := url.Values{"token": {text(tokens, kind)}, "client_id": {other}}
		r.wantError(r.post(revokePath, form), http.StatusBadRequest, "invalid_grant")
		form.Set("client_id", client)
		for _, token := range []string{"unknown", "kha_Zy4x.a", form.Get("token")} {
			form.Set("token", token)
			if w := r.post(revokePath, form); w.Code != http.StatusOK {
				t.Errorf("%s: %d %s", token, w.Code, w.Body)
			}
		}
		if r.store.live() {
			t.Errorf("%s: the grant lives on", kind)
		}
	}
}

func TestUnavailableIsNever401(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	client, tokens := r.signIn()
	refresh := refreshForm(client, text(tokens, "refresh_token"))
	check := func() {
		t.Helper()
		r.wantError(r.post(tokenPath, refresh), http.StatusServiceUnavailable, "temporarily_unavailable")
		_, err := r.s.Access(t.Context(), text(tokens, "access_token"))
		w := httptest.NewRecorder()
		r.s.Refuse(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil), err)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("access: %d %v", w.Code, err)
		}
	}
	r.store.down = errors.New("upgrading")
	check()
	if code := r.authorise(authorisation(client, callback)).Code; code != http.StatusServiceUnavailable {
		t.Errorf("authorise: %d", code)
	}
	r.store.down, r.store.broken = nil, errors.New("no quorum")
	check()
	r.store.broken = nil
	if !r.store.live() {
		t.Error("the grant ended")
	}
}

func TestChallenge(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil)
	w := httptest.NewRecorder()
	r.s.Refuse(w, req, ErrInvalidToken)
	want := `Bearer scope="kubehenge", resource_metadata="` + public + `/.well-known/oauth-protected-resource/mcp"`
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != want {
		t.Errorf("%d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	req.Header.Set("Authorization", "Bearer x")
	w = httptest.NewRecorder()
	r.s.Refuse(w, req, ErrInvalidToken)
	if !strings.HasSuffix(w.Header().Get("WWW-Authenticate"), `, error="invalid_token"`) {
		t.Errorf("%q", w.Header().Get("WWW-Authenticate"))
	}
}
