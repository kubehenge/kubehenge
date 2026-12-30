package ui

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// assisting is an appliance's interface with assistants, and admin@pve signed in.
func assisting(t *testing.T) (*harness, *browser) {
	t.Helper()
	h := newHarness(t, cluster("default", "one"), &corev1.ConfigMap{Namespace: "kubehenge-system", Name: assistantsConfigMap})
	h.restart(onAppliance(t))
	h.server.PublicURL = "https://kubehenge.example"
	b := h.browser()
	b.signIn("admin@pve")
	h.server.finishing.Wait()
	return h, b
}

func newGrantBody(h *harness, state assist.State) string {
	return `{"name":"laptop","switches":{"add_nodes":"` + string(state) + `"},"ends":"` + h.clock.Add(24*time.Hour).Format(time.RFC3339) + `"}`
}

func decodeInto[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return v
}

type connected struct {
	Grant grantView `json:"grant"`
	Key   string    `json:"key"`
}

func connectKey(h *harness, b *browser) connected {
	h.t.Helper()
	rec := b.do("POST", "/api/assistants", newGrantBody(h, assist.Approval))
	expect(h.t, rec, http.StatusCreated)
	return decodeInto[connected](h.t, rec)
}

func listed(t *testing.T, b *browser) assistantsView {
	t.Helper()
	rec := b.do("GET", "/api/assistants", "")
	expect(t, rec, http.StatusOK)
	return decodeInto[assistantsView](t, rec)
}

func tokenNames(h *harness) []string {
	const user = "admin@pve"
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	names := make([]string, 0, len(h.accounts.apiTokens[user]))
	for _, k := range h.accounts.apiTokens[user] {
		names = append(names, k.Name)
	}
	return names
}

func TestAListingThatKeepsTheNoticeLeavesItForThePerson(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	a := h.server.Appliance
	connectKey(h, b)
	file := filepath.Join(a.Dir, "assistants.sealed")
	older, err := os.ReadFile(file) //nolint:gosec // a path of the test's own
	if err != nil {
		t.Fatal(err)
	}
	connectKey(h, b)
	if err := os.WriteFile(file, older, 0o600); err != nil { //nolint:gosec // G703: a path of the test's own
		t.Fatal(err)
	}
	h.restart(a)
	b = h.browser()
	b.signIn("admin@pve")
	rec := b.do("GET", "/api/assistants?keepNotice", "")
	expect(t, rec, http.StatusOK)
	if !listed(t, b).Restored || listed(t, b).Restored {
		t.Fatal("the notice is not the person's to see once")
	}
}

func TestConnectingAndEndingAnAssistant(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	// Another appliance's token, which this one leaves alone.
	h.accounts.apiTokens = map[string][]pve.APIToken{"admin@pve": {{Name: "ci"}, {Name: assistantTokenPrefix + "other"}}}
	made := connectKey(h, b)
	if !strings.HasPrefix(made.Key, "khk_") || !made.Grant.Mine || made.Grant.Tokens != nil {
		t.Fatalf("%+v", made)
	}
	names := tokenNames(h)
	if len(names) != 3 || !strings.HasPrefix(names[2], assistantTokenPrefix) || h.accounts.apiTokens["admin@pve"][2].PrivSep {
		t.Fatal(names)
	}
	got := listed(t, b)
	if !got.Key || !got.OAuth || got.Why != "" || !got.Administrator || len(got.Grants) != 1 {
		t.Fatalf("%+v", got)
	}
	cm := &corev1.ConfigMap{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: assistantsConfigMap}, cm); err != nil {
		t.Fatal(err)
	}
	if cm.Data[counterKey] != "1" {
		t.Fatal(cm.Data)
	}
	if err := (grantCounter{h.server}).Keep(t.Context(), 0); err == nil {
		t.Fatal("the counter was lowered")
	}

	mark, err := h.server.grants.Mark(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.accounts.mu.Lock()
	h.accounts.apiTokens["admin@pve"] = append(h.accounts.apiTokens["admin@pve"],
		pve.APIToken{Name: assistantTokenPrefix + mark + "-stray"})
	h.accounts.mu.Unlock()
	expect(t, b.do("DELETE", "/api/assistants/"+made.Grant.ID, ""), http.StatusNoContent)
	if names := tokenNames(h); len(names) != 2 || len(listed(t, b).Grants) != 0 {
		t.Fatal(names)
	}
}

func TestAnOldSignInMayRaiseAndLift(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	made := connectKey(h, b)
	h.clock = h.clock.Add(time.Hour)
	path := "/api/assistants/" + made.Grant.ID + "/switches"
	expect(t, b.do("PUT", path, `{"switches":{"add_nodes":"allowed"}}`), http.StatusOK)
	expect(t, b.do("PUT", "/api/clusters/default/one/assistants", `{"readOnly":true}`), http.StatusNoContent)
	expect(t, b.do("PUT", "/api/clusters/default/one/assistants", `{"readOnly":false}`), http.StatusNoContent)
	expect(t, b.do("PUT", "/api/assistants/policy", `{"forbidAllowed":false}`), http.StatusNoContent)
}

func TestACommandLineSessionConnectsButDoesNotWiden(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	made := connectKey(h, b)
	cli := &browser{h: h, cli: true}
	cli.signIn("admin@pve")
	expect(t, cli.do("POST", "/api/assistants", newGrantBody(h, assist.Approval)), http.StatusCreated)
	path := "/api/assistants/" + made.Grant.ID + "/switches"
	expect(t, cli.do("PUT", path, `{"switches":{"add_nodes":"allowed"}}`), http.StatusForbidden)
	expect(t, cli.do("PUT", path, `{"switches":{"add_nodes":"off"}}`), http.StatusOK)
	rec := cli.do("POST", "/api/assistants/stop", `{}`)
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"stopped":2`) {
		t.Fatal(rec.Body)
	}
	one := "/api/assistants/" + made.Grant.ID
	expect(t, cli.do("PUT", one+"/stopped", `{"stopped":false}`), http.StatusForbidden)
	expect(t, b.do("PUT", one+"/stopped", `{"stopped":false}`), http.StatusOK)
	expect(t, b.do("PUT", one+"/ends", `{}`), http.StatusOK)
	rec = b.do("PUT", one+"/key", "")
	expect(t, rec, http.StatusOK)
	if again := decodeInto[connected](t, rec); again.Key == made.Key || again.Grant.Name != "laptop" || !again.Grant.Ends.IsZero() {
		t.Fatalf("%+v", again)
	}
}

func TestOnlyAnAdministratorReachesOthersAssistants(t *testing.T) {
	t.Parallel()
	h, admin := assisting(t)
	made := connectKey(h, admin)
	dev := h.browser()
	dev.signIn("dev@pve")
	connectKey(h, dev)
	if got := listed(t, dev); got.Administrator || len(got.Grants) != 1 || !got.Grants[0].Mine {
		t.Fatalf("%+v", got)
	}
	if got := listed(t, admin); len(got.Grants) != 2 {
		t.Fatalf("%+v", got)
	}
	expect(t, dev.do("DELETE", "/api/assistants/"+made.Grant.ID, ""), http.StatusNotFound)
	expect(t, dev.do("PUT", "/api/assistants/"+made.Grant.ID+"/switches", `{"switches":{"add_nodes":"off"}}`), http.StatusNotFound)
	expect(t, dev.do("POST", "/api/assistants/stop-all", `{}`), http.StatusForbidden)
	expect(t, dev.do("PUT", "/api/assistants/policy", `{"forbidAllowed":true}`), http.StatusForbidden)
	rec := admin.do("POST", "/api/assistants/stop-all", `{}`)
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"stopped":2`) || len(listed(t, dev).Grants) != 1 {
		t.Fatal(rec.Body)
	}
}

func TestAForbiddenAllowedIsRefused(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	made := connectKey(h, b)
	expect(t, b.do("PUT", "/api/assistants/policy", `{"forbidAllowed":true}`), http.StatusNoContent)
	if !listed(t, b).ForbidAllowed {
		t.Fatal("the ban is not told")
	}
	expect(t, b.do("POST", "/api/assistants", newGrantBody(h, assist.Allowed)), http.StatusConflict)
	expect(t, b.do("PUT", "/api/assistants/"+made.Grant.ID+"/switches", `{"switches":{"add_nodes":"allowed"}}`), http.StatusConflict)
}

func assistantsData(t *testing.T, h *harness) *corev1.ConfigMap {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: assistantsConfigMap}, cm); err != nil {
		t.Fatal(err)
	}
	return cm
}

func TestTheBanOnAllowedOutlivesTheGrantsFile(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	connectKey(h, b)
	expect(t, b.do("PUT", "/api/assistants/policy", `{"forbidAllowed":true}`), http.StatusNoContent)
	connectKey(h, b)
	if data := assistantsData(t, h).Data; data[forbidAllowedKey] != "true" || data[counterKey] != "2" {
		t.Fatal(data)
	}
	a := h.server.Appliance
	if err := os.Remove(filepath.Join(a.Dir, "assistants.sealed")); err != nil {
		t.Fatal(err)
	}
	h.restart(a)
	b.signIn("admin@pve")
	if got := listed(t, b); got.Lost == nil || !got.ForbidAllowed {
		t.Fatalf("%+v", got)
	}
}

func TestAnUnreadableBanForbids(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	for _, c := range []struct {
		value  string
		status int
	}{{"yes", http.StatusConflict}, {"", http.StatusConflict}, {"false", http.StatusCreated}} {
		cm := assistantsData(t, h)
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[forbidAllowedKey] = c.value
		if err := h.kube.Update(t.Context(), cm); err != nil {
			t.Fatal(err)
		}
		expect(t, b.do("POST", "/api/assistants", newGrantBody(h, assist.Allowed)), c.status)
	}
	if err := h.kube.Delete(t.Context(), assistantsData(t, h)); err != nil {
		t.Fatal(err)
	}
	if why := h.server.noAllowed(t.Context()); !errors.Is(why, conflict("Upgrade the management cluster")) {
		t.Fatal(why)
	}
}

func TestAMissingConfigMapAsksForTheUpgrade(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	if err := h.kube.Delete(t.Context(), assistantsData(t, h)); err != nil {
		t.Fatal(err)
	}
	const why = "Upgrade the management cluster"
	if got := listed(t, b); got.Why != why || got.Key || got.ForbidAllowed {
		t.Fatalf("%+v", got)
	}
	rec := b.do("POST", "/api/assistants", newGrantBody(h, assist.Allowed))
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), why) {
		t.Fatal(rec.Body)
	}
}

func TestAnUnansweredReadOfTheBanIsNoBan(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	kube, ok := h.server.currentKube().(client.WithWatch)
	if !ok {
		t.Fatal("the fake client does not watch")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == assistantsConfigMap {
				return errors.New("no answer")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}))
	if got := listed(t, b); got.Why != "" || got.ForbidAllowed {
		t.Fatalf("%+v", got)
	}
	rec := b.do("POST", "/api/assistants", newGrantBody(h, assist.Allowed))
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "does not answer") {
		t.Fatal(rec.Body)
	}
	expect(t, b.do("POST", "/api/assistants", newGrantBody(h, assist.Approval)), http.StatusCreated)
}

func TestASignedOutAssistantIsReconnectedUnlessANewOneIsAsked(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	signOut := func(more string) {
		exchange := consentWith(h, b, more)
		expect(t, h.tokenRequest(exchange), http.StatusOK)
		// A code used twice ends the tokens and keeps the grant.
		expect(t, h.tokenRequest(exchange), http.StatusBadRequest)
	}
	signOut("")
	signOut("")
	if got := listed(t, b).Grants; len(got) != 1 {
		t.Fatalf("reconnecting made %d assistants", len(got))
	}
	signOut(`"new":true,`)
	if got := listed(t, b).Grants; len(got) != 2 {
		t.Fatalf("asking for a new one left %d assistants", len(got))
	}
}

func TestTheSameClientConnectingAgainReplacesItsAssistant(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	id := registerClient(h)
	expect(t, h.tokenRequest(consentAs(h, b, id, "")), http.StatusOK)
	first := listed(t, b).Grants[0]
	h.clock = h.clock.Add(time.Minute)
	expect(t, h.tokenRequest(consentAs(h, b, id, "")), http.StatusOK)
	got := listed(t, b).Grants
	if len(got) != 1 || got[0].ID == first.ID || got[0].Client != "Test" {
		t.Fatalf("%+v", got)
	}
	expect(t, h.tokenRequest(consentTo(h, b)), http.StatusOK)
	if got = listed(t, b).Grants; len(got) != 2 {
		t.Fatalf("another registration left %d assistants", len(got))
	}
}

func TestSomeoneWhoCanOnlyViewIsToldSo(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	if listed(t, b).ViewOnly {
		t.Fatal("the administrator can only view")
	}
	h.accounts.passwords["view@pve"] = "secret"
	h.accounts.grants["view@pve"] = map[string][]string{"/": {"VM.Audit"}}
	viewer := h.browser()
	viewer.signIn("view@pve")
	if !listed(t, viewer).ViewOnly {
		t.Fatal("a viewer is offered changes")
	}
}

func TestAnOldAccessControlIsOnlyTold(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	h.accounts.accessControlErr = fmt.Errorf("%w: pve2 has 9.2.0. Update it to 9.2.1 or newer", pve.ErrAccessControlOld)
	if got := listed(t, b); !got.Key || !got.OAuth || got.Why != "" || len(got.OldNodes) != 1 {
		t.Fatalf("%+v", got)
	}
	connectKey(h, b)
}

func TestTheReadOnlyMark(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	path := "/api/clusters/default/one/assistants"
	expect(t, b.do("PUT", path, `{"readOnly":true}`), http.StatusNoContent)
	rec := b.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"assistantsReadOnly":true`) {
		t.Fatal(rec.Body)
	}
	cli := &browser{h: h, cli: true}
	cli.signIn("admin@pve")
	expect(t, cli.do("PUT", path, `{"readOnly":false}`), http.StatusForbidden)
	expect(t, b.do("PUT", path, `{"readOnly":false}`), http.StatusNoContent)
}

func (h *harness) tokenRequest(form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(h.t.Context(), http.MethodPost, "https://kubehenge.example/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

const (
	oauthRedirect = "http://127.0.0.1/callback"
	oauthVerifier = "a-verifier-of-at-least-forty-three-characters-long"
)

// consentTo registers a client, asks for consent and allows it. It returns the code's exchange.
func consentTo(h *harness, b *browser) url.Values {
	h.t.Helper()
	return consentWith(h, b, "")
}

// consentWith also answers with more, fields of the consent written before the others.
func consentWith(h *harness, b *browser, more string) url.Values {
	h.t.Helper()
	return consentAs(h, b, registerClient(h), more)
}

func registerClient(h *harness) string {
	t := h.t
	t.Helper()
	registration := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://kubehenge.example/oauth/register",
		strings.NewReader(`{"client_name":"Test","redirect_uris":["`+oauthRedirect+`"]}`))
	registration.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, registration)
	expect(t, rec, http.StatusCreated)
	id, ok := decodeInto[map[string]any](t, rec)["client_id"].(string)
	if !ok {
		t.Fatal("no client_id:", rec.Body)
	}
	return id
}

func consentAs(h *harness, b *browser, id, more string) url.Values {
	t := h.t
	t.Helper()
	sum := sha256.Sum256([]byte(oauthVerifier))
	query := url.Values{
		"client_id": {id}, "redirect_uri": {oauthRedirect}, "response_type": {"code"}, "state": {"xyz"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"resource": {"https://kubehenge.example/mcp"},
	}
	rec := b.do("GET", "/oauth/authorize?"+query.Encode(), "")
	expect(t, rec, http.StatusFound)
	to, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/assistants/consent/" + to.Query().Get("request")
	rec = b.do("GET", path, "")
	expect(t, rec, http.StatusOK)
	if got := decodeInto[consentView](t, rec); got.Client != "Test" || got.Redirect != "127.0.0.1" {
		t.Fatalf("%+v", got)
	}
	rec = b.do("POST", path, `{"allow":true,`+more+`"switches":{},"ends":"`+h.clock.Add(time.Hour).Format(time.RFC3339)+`"}`)
	expect(t, rec, http.StatusOK)
	back, err := url.Parse(decodeInto[map[string]string](t, rec)["location"])
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{
		"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")}, "client_id": {id},
		"redirect_uri": {oauthRedirect}, "code_verifier": {oauthVerifier}, "fingerprint": {back.Query().Get("fingerprint")},
	}
}

func TestSigningInWithOAuth(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	exchange := consentTo(h, b)
	expect(t, h.tokenRequest(exchange), http.StatusOK)
	got := listed(t, b)
	if len(got.Grants) != 1 || got.Grants[0].Made != assist.ByOAuth || got.Grants[0].Name != "Test" || got.Grants[0].Tokens != nil {
		t.Fatalf("%+v", got)
	}
	h.clock = h.clock.Add(10 * time.Minute)
	h.server.oauth.Tidy(t.Context())
	if len(listed(t, b).Grants) != 1 {
		t.Fatal("a grant with tokens was ended")
	}
}

// A code that a restart forgot leaves a grant without tokens, which ends.
func TestAnUnusedOAuthGrantEnds(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	consentTo(h, b)
	h.restart(h.server.Appliance)
	h.server.PublicURL = "https://kubehenge.example"
	h.clock = h.clock.Add(10 * time.Minute)
	h.server.oauth.Tidy(t.Context())
	b.signIn("admin@pve")
	if got := listed(t, b); len(got.Grants) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestOAuthPathsNeedTheAppliance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("GET", "/.well-known/oauth-authorization-server", ""), http.StatusNotFound)
	if got := listed(t, b); got.Key || got.OAuth || got.Why != noAssistants {
		t.Fatalf("%+v", got)
	}
	expect(t, b.do("POST", "/api/assistants/stop", `{}`), http.StatusConflict)
}
