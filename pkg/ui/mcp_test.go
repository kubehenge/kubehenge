package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

// mcpServer serves h over TLS on 127.0.0.1, whose address is then the public one.
func mcpServer(t *testing.T, h *harness) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h.server.Handler())
	t.Cleanup(srv.Close)
	h.server.PublicURL = srv.URL
	return srv
}

type bearing struct {
	token string
	next  http.RoundTripper
}

func (b bearing) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func mcpClient(t *testing.T, srv *httptest.Server, token string) (*sdk.ClientSession, error) {
	t.Helper()
	client := srv.Client()
	client.Transport = bearing{token: token, next: client.Transport}
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(),
		&sdk.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: client, DisableStandaloneSSE: true}, nil)
	if err == nil {
		t.Cleanup(func() { _ = session.Close() })
	}
	return session, err
}

func mcpSession(t *testing.T, srv *httptest.Server, token string) *sdk.ClientSession {
	t.Helper()
	session, err := mcpClient(t, srv, token)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func toolText(t *testing.T, s *sdk.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("%s: %+v", name, res.Content)
	}
	return text.Text, res.IsError
}

// keyed is a second assistant of the administrator's, with a key.
func (a *asking) keyed(t *testing.T) (assist.Grant, string) {
	t.Helper()
	g, key, err := a.server.grants.Add(t.Context(), &assist.NewGrant{
		Person: "admin@pve", Name: "desk", Made: assist.ByKey, PVEToken: "admin@pve!assistant=secret",
		Switches: map[string]assist.State{"list_clusters": assist.On, "get_cluster": assist.On, "silence_alerts": assist.Approval},
		Ends:     a.clock.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return g, key
}

func TestAnAssistantReadsAndAsks(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	g, key := a.keyed(t)
	srv := mcpServer(t, a.harness)
	session := mcpSession(t, srv, key)

	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
	}
	if !names["get_cluster"] || !names["silence_alerts"] || !names["delete_cluster"] {
		t.Fatalf("tools = %v", names)
	}
	cluster := map[string]any{"namespace": a.key.Namespace, "cluster": a.key.Name}
	if text, failed := toolText(t, session, "get_cluster", cluster); failed || !strings.Contains(text, a.key.Name) {
		t.Fatalf("get_cluster: %s", text)
	}

	until, err := json.Marshal(silenceRequest{Until: a.clock.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	args := a.args()
	args.Body = until
	made, err := mcpEndpoint{a.server}.Ask(t.Context(), &g, "silence_alerts", args, "noisy")
	if err != nil {
		t.Fatal(err)
	}
	if made.State != string(assist.Waiting) || made.Link != srv.URL+"/approvals/"+made.ID || a.state(t, made.ID) != assist.Waiting {
		t.Fatalf("%+v", made)
	}
	if text, failed := toolText(t, session, "get_request", map[string]any{}); failed || !strings.Contains(text, made.ID) {
		t.Fatalf("open requests: %s", text)
	}
	if text, failed := toolText(t, session, "withdraw_request", map[string]any{"id": made.ID}); failed || !strings.Contains(text, "withdrawn") {
		t.Fatalf("withdraw_request: %s", text)
	}
	if text, failed := toolText(t, session, "get_request", map[string]any{"id": "nothing"}); !failed || !strings.Contains(text, "not_found") {
		t.Fatalf("get_request: %s", text)
	}

	entries, err := a.server.assistantLog.since(time.Time{}, activityShown, func(*activityEntry) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	lines, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"assistant read", "assistant asked for a change", "assistant withdrew a request", `"assistant":"desk"`,
		`"cluster":"` + a.key.String() + `"`, "admin@pve",
	} {
		if !strings.Contains(string(lines), want) {
			t.Errorf("no %s in %s", want, lines)
		}
	}
	// Neither the key nor what was answered is kept.
	for _, never := range []string{key, "assistant=secret", "v1.36"} {
		if strings.Contains(string(lines), never) {
			t.Errorf("%s in %s", never, lines)
		}
	}
	own, err := a.server.activityLog.since(time.Time{}, activityShown, func(e *activityEntry) bool {
		return strings.HasPrefix(e.What, "assistant read")
	})
	if err != nil || len(own) != 0 {
		t.Errorf("in the activity log: %+v, %v", own, err)
	}
}

func TestAnAssistantMeetsItsPersonsRefusal(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	_, key := a.keyed(t)
	session := mcpSession(t, mcpServer(t, a.harness), key)
	a.accounts.mu.Lock()
	a.accounts.grants["admin@pve"] = map[string][]string{}
	a.accounts.mu.Unlock()
	a.clock = a.clock.Add(10 * time.Minute)
	a.admin.signIn("admin@pve")
	rec := a.admin.do("GET", "/api/clusters/"+a.key.String(), "")
	if rec.Code < http.StatusBadRequest {
		t.Fatalf("the browser is not refused: %d %s", rec.Code, rec.Body)
	}
	said := decodeInto[map[string]string](t, rec)["error"]
	text, failed := toolText(t, session, "get_cluster", map[string]any{"namespace": a.key.Namespace, "cluster": a.key.Name})
	if !failed || !strings.Contains(text, said) {
		t.Fatalf("get_cluster: %s, the browser: %s", text, said)
	}
}

func TestAnEndedGrantIsRefusedAtTheNextCall(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	g, key := a.keyed(t)
	session := mcpSession(t, mcpServer(t, a.harness), key)
	if _, err := session.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.server.grants.End(t.Context(), g.ID); err != nil {
		t.Fatal(err)
	}
	// A call, as a client may answer a list from its cache.
	if _, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: "list_clusters"}); err == nil {
		t.Fatal("an ended grant calls a tool")
	}
}

type lostCounter struct{}

func (lostCounter) Kept(context.Context) (uint64, error) { return 0, errors.New("unreachable") }

func (lostCounter) Keep(context.Context, uint64) error { return errors.New("unreachable") }

type pinged struct {
	Status     string
	StatusCode int
	Header     http.Header
}

func ping(t *testing.T, srv *httptest.Server, change func(*http.Request)) pinged {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	change(r)
	res, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return pinged{res.Status, res.StatusCode, res.Header}
}

func TestTheEndpointRefuses(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	key := connectKey(h, b).Key
	srv := mcpServer(t, h)
	keyed := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }
	if res := ping(t, srv, keyed); res.StatusCode != http.StatusOK {
		t.Fatalf("with the key: %s", res.Status)
	}

	// No token: the challenge leads to the metadata OAuth discovery reads.
	res := ping(t, srv, func(*http.Request) {})
	challenge := res.Header.Get("WWW-Authenticate")
	_, after, found := strings.Cut(challenge, `resource_metadata="`)
	metadata, _, _ := strings.Cut(after, `"`)
	if res.StatusCode != http.StatusUnauthorized || !found {
		t.Fatalf("%s %q", res.Status, challenge)
	}
	for url, want := range map[string]string{
		metadata: srv.URL + "/mcp",
		srv.URL + "/.well-known/oauth-authorization-server": srv.URL + "/oauth/token",
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		found, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		err = json.NewDecoder(found.Body).Decode(&body)
		_ = found.Body.Close()
		raw, marshalled := json.Marshal(body)
		if err != nil || marshalled != nil || !strings.Contains(string(raw), want) {
			t.Fatalf("%s: %v %s", url, err, raw)
		}
	}

	for name, change := range map[string]func(*http.Request){
		"host":   func(r *http.Request) { r.Host = "evil.example" },
		"origin": func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
	} {
		foreign := ping(t, srv, func(r *http.Request) { keyed(r); change(r) })
		if foreign.StatusCode != http.StatusForbidden {
			t.Errorf("a foreign %s: %s", name, foreign.Status)
		}
	}
	// The grants' tokens work nowhere but the endpoint.
	res = ping(t, srv, func(r *http.Request) {
		keyed(r)
		r.Method, r.URL.Path, r.Body, r.ContentLength = http.MethodGet, "/api/clusters", http.NoBody, 0
	})
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("a key on the interface's route: %s", res.Status)
	}

	store, err := assist.NewStore(h.server.Appliance.Dir, lostCounter{})
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(func() time.Time { return h.clock })
	h.server.grants = store
	if res := ping(t, srv, keyed); res.StatusCode != http.StatusOK {
		t.Errorf("with no counter: %s", res.Status)
	}
}

func TestAnOAuthTokenOpensTheEndpoint(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	rec := h.tokenRequest(consentTo(h, b))
	expect(t, rec, http.StatusOK)
	token, ok := decodeInto[map[string]any](t, rec)["access_token"].(string)
	if !ok {
		t.Fatal("no access token")
	}
	srv := mcpServer(t, h)
	if _, err := mcpSession(t, srv, token).ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(2 * time.Hour)
	res := ping(t, srv, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) })
	if res.StatusCode != http.StatusUnauthorized || !strings.Contains(res.Header.Get("WWW-Authenticate"), "invalid_token") {
		t.Errorf("a stale token: %s %s", res.Status, res.Header)
	}
}

func TestTheDemoRefusesAnAssistantWithoutAKey(t *testing.T) {
	t.Parallel()
	s, _ := newDemo(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://127.0.0.1/mcp", http.NoBody))
	expect(t, rec, http.StatusUnauthorized)
}

func TestTheChangeAccessToolReachesTheServer(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed)
	g, key := a.keyed(t)
	session := mcpSession(t, mcpServer(t, a.harness), key)

	approved := func(args map[string]any) requestView {
		t.Helper()
		args["reason"] = "needed"
		text, failed := toolText(t, session, assist.ActionChangeAccess, args)
		var asked struct {
			ID    string              `json:"id"`
			State assist.RequestState `json:"state"`
		}
		if err := json.Unmarshal([]byte(text), &asked); err != nil || failed || asked.State != assist.Waiting {
			t.Fatalf("%v: %s %v", args, text, err)
		}
		rec := a.admin.do("POST", approvePath(asked.ID), `{}`)
		expect(t, rec, http.StatusOK)
		view := decodeInto[requestView](t, rec)
		if view.State != assist.Done {
			t.Fatalf("%v: %+v", args, view)
		}
		return view
	}

	approved(map[string]any{"right": map[string]any{"name": deleteClusterAction, "state": "approval", "loss": "ask"}})
	changed, err := a.server.grants.Grant(t.Context(), g.ID)
	if err != nil || changed.Switches[deleteClusterAction] != assist.Approval || changed.Loss != assist.LossAsk {
		t.Fatalf("%+v %v", changed, err)
	}
	view := approved(map[string]any{"api_token": map[string]any{"create": "ci"}})
	if raw, err := json.Marshal(view); err != nil || view.Once == "" || !strings.Contains(string(raw), "Has all your rights") {
		t.Fatalf("%s %v", raw, err)
	}
	narrow := approved(map[string]any{"api_token": map[string]any{"create": "narrow", "privsep": true}})
	if raw, err := json.Marshal(narrow); err != nil || narrow.Once == "" || strings.Contains(string(raw), "Has all your rights") {
		t.Fatalf("%s %v", raw, err)
	}
	approved(map[string]any{"namespace": a.key.Namespace, "cluster": a.key.Name, "read_only": true})
	if a.cluster(t).Annotations[assist.ReadOnlyAnnotation] == "" {
		t.Fatal(a.cluster(t).Annotations)
	}
	held := map[string]any{"namespace": a.key.Namespace, "cluster": a.key.Name, "action": "pause", "reason": "needed"}
	if text, _ := toolText(t, session, "pause_or_resume_cluster", held); !strings.Contains(text, `"ask"`) {
		t.Errorf("a change to a read-only cluster returns no ask: %s", text)
	}
}
