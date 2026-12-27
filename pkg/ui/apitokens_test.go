package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// The fake Proxmox VE lets a user manage their own tokens and refuses a token that tries.
func (f *fakeAccounts) ListTokens(_ context.Context, t *pve.Ticket, userid string) ([]pve.APIToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if userid == upgraderUser {
		if f.users[userid] == "" && f.upgraderTokens == nil {
			return nil, &pve.APIError{Status: "no such user ('" + userid + "')"}
		}
		listed := make([]pve.APIToken, 0, len(f.upgraderTokens))
		for _, name := range f.upgraderTokens {
			listed = append(listed, pve.APIToken{Name: name})
		}
		return listed, nil
	}
	if t.Token != "" || t.Username != userid {
		return nil, pve.ErrForbidden
	}
	return f.apiTokens[userid], nil
}

func (f *fakeAccounts) CreateToken(_ context.Context, t *pve.Ticket, userid, name, comment string, expire int64, privsep bool) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t.Token != "" || t.Username != userid {
		return "", "", pve.ErrForbidden
	}
	if f.apiTokens == nil {
		f.apiTokens = map[string][]pve.APIToken{}
	}
	f.apiTokens[userid] = append(f.apiTokens[userid], pve.APIToken{Name: name, Comment: comment, Expire: expire, PrivSep: privsep})
	return userid + "!" + name, "0f1e2d3c", nil
}

func (f *fakeAccounts) DeleteToken(_ context.Context, t *pve.Ticket, userid, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if userid == upgraderUser {
		f.deletedUpgraderTokens = append(f.deletedUpgraderTokens, name)
		return nil
	}
	if t.Token != "" || t.Username != userid {
		return pve.ErrForbidden
	}
	if f.apiTokens == nil {
		return nil
	}
	kept := f.apiTokens[userid][:0]
	for _, k := range f.apiTokens[userid] {
		if k.Name != name {
			kept = append(kept, k)
		}
	}
	f.apiTokens[userid] = kept
	return nil
}

func TestManagingOwnAPITokens(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	b.signIn("dev@pve")

	// A token has its user's privileges and lasts a year, unless the request says more.
	rec := b.do("POST", "/api/tokens", `{"name":"ci","comment":"pipeline"}`)
	expect(t, rec, http.StatusCreated)
	var made createdAPIToken
	if err := json.Unmarshal(rec.Body.Bytes(), &made); err != nil {
		t.Fatal(err)
	}
	if made.ID != "dev@pve!ci" || made.Secret != "0f1e2d3c" || made.PrivSep || made.Expires == nil {
		t.Fatalf("created = %+v", made)
	}
	if left := time.Until(*made.Expires); left < 364*24*time.Hour || left > 366*24*time.Hour {
		t.Errorf("expires in %v", left)
	}
	expect(t, b.do("POST", "/api/tokens", `{"name":"forever","expireDays":0,"privsep":true}`), http.StatusCreated)

	rec = b.do("GET", "/api/tokens", "")
	expect(t, rec, http.StatusOK)
	var v apiTokensView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.User != "dev@pve" || v.ReadOnly != "" || len(v.Tokens) != 2 {
		t.Fatalf("view = %+v", v)
	}
	if got := v.Tokens[0]; got.Name != "ci" || got.Comment != "pipeline" || got.PrivSep || got.Expires == nil {
		t.Errorf("first token = %+v", got)
	}
	if got := v.Tokens[1]; got.Name != "forever" || !got.PrivSep || got.Expires != nil {
		t.Errorf("second token = %+v", got)
	}
	if strings.Contains(rec.Body.String(), "0f1e2d3c") {
		t.Error("a listed token shows its secret")
	}

	expect(t, b.do("DELETE", "/api/tokens/ci", ""), http.StatusNoContent)
	rec = b.do("GET", "/api/tokens", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || len(v.Tokens) != 1 || v.Tokens[0].Name != "forever" {
		t.Fatalf("after revoking: %s, %v", rec.Body, err)
	}
}

func TestAPITokenRequestsAreChecked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	b.signIn("dev@pve")
	for _, body := range []string{
		`{"name":"a"}`, `{"name":"1st"}`, `{"name":"has space"}`, `{"name":"ok","expireDays":-1}`,
		`{"name":"ok","expireDays":99999}`, `{"name":"ok","comment":"two\nlines"}`,
	} {
		expect(t, b.do("POST", "/api/tokens", body), http.StatusUnprocessableEntity)
	}
	expect(t, b.do("DELETE", "/api/tokens/has%20space", ""), http.StatusUnprocessableEntity)
	if len(h.accounts.apiTokens["dev@pve"]) != 0 {
		t.Error("a refused request made a token")
	}
	expect(t, h.browser().do("GET", "/api/tokens", ""), http.StatusUnauthorized)
}

// Proxmox VE refuses token management to a token, so a token sees its user's page read-only.
func TestAPITokensAreReadOnlyThroughAToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	script := &browser{h: h, token: "dev@pve!ci=secret"} //nolint:gosec // the fake accounts' own
	rec := script.do("GET", "/api/tokens", "")
	expect(t, rec, http.StatusOK)
	var v apiTokensView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.User != "dev@pve" || v.ReadOnly == "" || len(v.Tokens) != 0 {
		t.Fatalf("view = %+v", v)
	}
	expect(t, script.do("POST", "/api/tokens", `{"name":"more"}`), http.StatusForbidden)
	expect(t, script.do("DELETE", "/api/tokens/ci", ""), http.StatusForbidden)

	// The same holds for a browser session that signed in with a token.
	b := h.browser()
	expect(t, b.do("POST", "/api/session/token", tokenSignIn), http.StatusOK)
	rec = b.do("GET", "/api/tokens", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v.ReadOnly == "" {
		t.Fatalf("session view = %s, %v", rec.Body, err)
	}
	expect(t, b.do("POST", "/api/tokens", `{"name":"more"}`), http.StatusForbidden)
}
