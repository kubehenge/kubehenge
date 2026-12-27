package pve

import (
	"cmp"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeUsersAPI is Proxmox VE's user, role, ACL and token API, recording every call as "METHOD path
// form". acl is what it lists. failToken has it refuse to make tokens.
type fakeUsersAPI struct {
	mu        sync.Mutex
	users     map[string]bool
	comments  map[string]string
	acl       []map[string]any
	changes   []string
	failToken bool
	// failSignIn has a token's calls refused.
	failSignIn bool
	// refuseUsers has the caller lack the right on the users there.
	refuseUsers bool
}

func (f *fakeUsersAPI) accounts(t *testing.T) *Accounts {
	t.Helper()
	reply := func(w http.ResponseWriter, data any) {
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Error(err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/access/", func(w http.ResponseWriter, r *http.Request) {
		token := strings.HasPrefix(r.Header.Get("Authorization"), "PVEAPIToken=")
		if r.Method != http.MethodGet && !token && r.Header.Get("Csrfpreventiontoken") != "csrf" {
			http.Error(w, "no CSRF token", http.StatusUnauthorized)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		f.changes = append(f.changes, strings.TrimSpace(r.Method+" "+path+" "+r.PostForm.Encode()))
		if data, ok := f.listOrAccept(r.Method, path, token); ok {
			reply(w, data)
			return
		}
		user := strings.TrimPrefix(path, "/access/users/")
		index, isIndex := strings.CutSuffix(user, "/token")
		if f.refused(w, r, user) {
			return
		}
		switch {
		case r.Method == http.MethodGet && isIndex && f.users[index]:
			reply(w, []any{})
		case (r.Method == http.MethodDelete || r.Method == http.MethodGet) && strings.HasPrefix(path, "/access/users/"):
			user = cmp.Or(index, user)
			if !f.users[user] {
				// Proxmox VE puts its message in the status line, which net/http cannot write.
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = conn.Close() }()
				_, _ = io.WriteString(conn, "HTTP/1.1 500 no such user ('"+user+"')\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
				return
			}
			if r.Method == http.MethodGet {
				reply(w, map[string]any{"comment": f.comments[user]})
				return
			}
			delete(f.users, user)
			reply(w, nil)
		case r.Method == http.MethodPost && path == "/access/users":
			f.users[r.PostForm.Get("userid")] = true
			if f.comments == nil {
				f.comments = map[string]string{}
			}
			f.comments[r.PostForm.Get("userid")] = r.PostForm.Get("comment")
			reply(w, nil)
		case r.Method == http.MethodPut && path == "/access/acl":
			reply(w, nil)
		case r.Method == http.MethodPost && strings.Contains(path, "/token/") && !f.failToken:
			user, name, _ := strings.Cut(strings.TrimPrefix(path, "/access/users/"), "/token/")
			reply(w, map[string]any{"full-tokenid": user + "!" + name, "value": "5ec2e7", "info": map[string]any{"privsep": 0}})
		default:
			http.Error(w, "refused", http.StatusInternalServerError)
		}
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccounts(Config{URL: srv.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// refused answers the reads Proxmox VE refuses the caller: the tokens of a user that is not there,
// but for root, and any read of a user without the right.
func (f *fakeUsersAPI) refused(w http.ResponseWriter, r *http.Request, user string) bool {
	if r.Method != http.MethodGet {
		return false
	}
	index, isIndex := strings.CutSuffix(user, "/token")
	root := strings.Contains(r.Header.Get("Cookie"), "root@pam")
	if isIndex && !root && (!f.users[index] || f.refuseUsers) || f.refuseUsers && f.users[user] {
		http.Error(w, "Permission check failed", http.StatusForbidden)
		return true
	}
	return false
}

// listOrAccept answers the calls that only list or are accepted as they are: a token deleting
// itself, the roles with one of the upgrader's there from before, the ACL, role and group changes.
func (f *fakeUsersAPI) listOrAccept(method, path string, token bool) (any, bool) {
	switch {
	case method == http.MethodDelete && strings.Contains(path, "/token/"):
		return nil, true
	case method == http.MethodGet && path == "/access/permissions" && token && !f.failSignIn:
		return map[string]any{}, true
	case method == http.MethodGet && path == "/access/roles":
		return []map[string]any{{"roleid": "KubehengeUpgrader"}, {"roleid": "Administrator"}}, true
	case method == http.MethodGet && path == "/access/acl":
		return f.acl, true
	case method == http.MethodPut && strings.HasPrefix(path, "/access/roles/"),
		method == http.MethodDelete && strings.HasPrefix(path, "/access/roles/"),
		method == http.MethodPost && path == "/access/roles",
		method == http.MethodPut && strings.HasPrefix(path, "/access/users/"):
		return nil, true
	}
	return nil, false
}

var alice = &Ticket{Username: "alice@pve", Ticket: "PVE:alice@pve:1", CSRF: "csrf"}

var testUpgrader = &Upgrader{
	User: "upgrader@pve", Token: "apply", Comment: "for upgrades", Group: "kubehenge-tokens",
	Roles:  map[string][]string{"KubehengeUpgrader": {"VM.Audit", "VM.PowerMgmt"}, "KubehengeUpgraderAudit": {"Sys.Audit"}},
	Grants: []Grant{{Path: "/", Role: "KubehengeUpgraderAudit", Propagate: true}, {Path: "/pool/kubehenge-management", Role: "KubehengeUpgrader", Propagate: true}},
}

func TestCreateUpgrader(t *testing.T) {
	t.Parallel()
	f := &fakeUsersAPI{users: map[string]bool{}}
	a := f.accounts(t)
	got, err := a.CreateUpgrader(t.Context(), alice, testUpgrader)
	if err != nil {
		t.Fatal(err)
	}
	if got != "upgrader@pve!apply=5ec2e7" {
		t.Fatalf("token = %q", got)
	}
	want := []string{
		"GET /access/users/upgrader@pve",
		"POST /access/users comment=for+upgrades&groups=kubehenge-tokens&userid=upgrader%40pve",
		"GET /access/roles",
		"PUT /access/roles/KubehengeUpgrader privs=VM.Audit%2CVM.PowerMgmt",
		"POST /access/roles privs=Sys.Audit&roleid=KubehengeUpgraderAudit",
		"PUT /access/users/upgrader@pve groups=kubehenge-tokens",
		"GET /access/acl",
		"PUT /access/acl path=%2F&propagate=1&roles=KubehengeUpgraderAudit&users=upgrader%40pve",
		"PUT /access/acl path=%2Fpool%2Fkubehenge-management&propagate=1&roles=KubehengeUpgrader&users=upgrader%40pve",
		"POST /access/users/upgrader@pve/token/apply comment=for+upgrades&privsep=0",
	}
	if !reflect.DeepEqual(f.changes, want) {
		t.Fatalf("changes:\n%s\nwant:\n%s", strings.Join(f.changes, "\n"), strings.Join(want, "\n"))
	}

	// Made again, the user left from before stays, with its other tokens.
	f.changes = nil
	if _, err := a.CreateUpgrader(t.Context(), alice, testUpgrader); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(f.changes, func(c string) bool { return strings.HasPrefix(c, "DELETE") }) || !f.users["upgrader@pve"] {
		t.Fatalf("changes = %v", f.changes)
	}

	if err := a.DeleteUser(t.Context(), alice, "upgrader@pve"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteUser(t.Context(), alice, "upgrader@pve"); err != nil {
		t.Fatalf("deleting a user that is gone: %v", err)
	}
}

// A user of that ID that Kubehenge did not make is refused and left, one it made is kept.
func TestCreateUpgraderRefusesAForeignUser(t *testing.T) {
	t.Parallel()
	f := &fakeUsersAPI{users: map[string]bool{"upgrader@pve": true}, comments: map[string]string{"upgrader@pve": "someone's"}}
	a := f.accounts(t)
	_, err := a.CreateUpgrader(t.Context(), alice, testUpgrader)
	if err == nil || !strings.Contains(err.Error(), "upgrader@pve exists and is not Kubehenge's") {
		t.Fatalf("err = %v", err)
	}
	if !f.users["upgrader@pve"] || slices.ContainsFunc(f.changes, func(c string) bool { return strings.HasPrefix(c, "DELETE") }) {
		t.Fatalf("the user was touched: %v", f.changes)
	}

	f.comments["upgrader@pve"] = testUpgrader.Comment
	if _, err := a.CreateUpgrader(t.Context(), alice, testUpgrader); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.changes, "DELETE /access/users/upgrader@pve") {
		t.Fatalf("changes = %v", f.changes)
	}
}

// Only the roles there are deleted.
func TestDeleteRoles(t *testing.T) {
	t.Parallel()
	f := &fakeUsersAPI{users: map[string]bool{}}
	if err := f.accounts(t).DeleteRoles(t.Context(), alice, []string{"KubehengeUpgrader", "KubehengeUpgraderAudit"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /access/roles", "DELETE /access/roles/KubehengeUpgrader"}
	if !reflect.DeepEqual(f.changes, want) {
		t.Fatalf("changes = %v, want %v", f.changes, want)
	}
}

// An upgrader made with Administrator on / holds the upgrader's grants alone afterwards, losing
// Administrator last. A grant it holds already is left as it is.
func TestGrantUpgraderTakesAdministratorAway(t *testing.T) {
	t.Parallel()
	f := &fakeUsersAPI{users: map[string]bool{"upgrader@pve": true}, acl: []map[string]any{
		{"path": "/", "roleid": "Administrator", "type": "user", "ugid": "upgrader@pve", "propagate": 1},
		{"path": "/", "roleid": "Administrator", "type": "user", "ugid": "root@pam", "propagate": 1},
		{"path": "/storage/old", "roleid": "KubehengeUpgrader", "type": "user", "ugid": "upgrader@pve", "propagate": 0},
		{"path": "/", "roleid": "KubehengeUpgraderAudit", "type": "user", "ugid": "upgrader@pve", "propagate": 1},
	}}
	a := f.accounts(t)
	if err := a.GrantUpgrader(t.Context(), alice, testUpgrader); err != nil {
		t.Fatal(err)
	}
	var acl []string
	for _, c := range f.changes {
		if strings.HasPrefix(c, "PUT /access/acl") {
			acl = append(acl, c)
		}
	}
	want := []string{
		"PUT /access/acl path=%2Fpool%2Fkubehenge-management&propagate=1&roles=KubehengeUpgrader&users=upgrader%40pve",
		"PUT /access/acl delete=1&path=%2Fstorage%2Fold&roles=KubehengeUpgrader&users=upgrader%40pve",
		"PUT /access/acl delete=1&path=%2F&roles=Administrator&users=upgrader%40pve",
	}
	if !reflect.DeepEqual(acl, want) {
		t.Fatalf("ACL changes:\n%s\nwant:\n%s", strings.Join(acl, "\n"), strings.Join(want, "\n"))
	}
}

// A token revokes itself, signed in as itself.
func TestRevokeToken(t *testing.T) {
	t.Parallel()
	f := &fakeUsersAPI{users: map[string]bool{}}
	a := f.accounts(t)
	if err := a.RevokeToken(t.Context(), "upgrader@pve!apply=5ec2e7"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"DELETE /access/users/upgrader@pve/token/apply"}; !reflect.DeepEqual(f.changes, want) {
		t.Fatalf("changes = %v", f.changes)
	}
}

func newAccountsFor(t *testing.T, srv *httptest.Server) *Accounts {
	t.Helper()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccounts(Config{URL: srv.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A token that is gone is refused as unauthenticated, which counts as revoked. A refusal of
// privileges does not.
func TestRevokeTokenAlreadyGone(t *testing.T) {
	t.Parallel()
	for status, wantErr := range map[int]bool{http.StatusUnauthorized: false, http.StatusForbidden: true} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "refused", status)
		}))
		t.Cleanup(srv.Close)
		a := newAccountsFor(t, srv)
		if err := a.RevokeToken(t.Context(), "upgrader@pve!apply=5ec2e7"); (err != nil) != wantErr {
			t.Errorf("status %d: %v", status, err)
		}
	}
}

// A user creates its own token with the ticket its password gets. A node that refuses that ticket
// at once runs a clock apart from the node that issued it.
func TestCreateOwnToken(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api2/json/access/ticket", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("username") != "web@pve" || r.FormValue("password") != "pa55word" {
			http.Error(w, "authentication failure", http.StatusUnauthorized)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"username": "web@pve", "ticket": "PVE:web@pve:1", "CSRFPreventionToken": "csrf"}}); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("POST /api2/json/access/users/web@pve/token/cluster", func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() || r.Header.Get("Cookie") != "PVEAuthCookie=PVE:web@pve:1" || r.Header.Get("Csrfpreventiontoken") != "csrf" || r.FormValue("privsep") != "0" {
			http.Error(w, "authentication failure", http.StatusUnauthorized)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"value": "5ec2e7"}}); err != nil {
			t.Error(err)
		}
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccounts(Config{URL: srv.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.CreateOwnToken(t.Context(), "web@pve", "pa55word", "cluster", "c"); err != nil || got != "5ec2e7" {
		t.Fatalf("CreateOwnToken = %q, %v", got, err)
	}
	refuse.Store(true)
	if _, err := a.CreateOwnToken(t.Context(), "web@pve", "pa55word", "cluster", "c"); !errors.Is(err, ErrNodesDisagree) {
		t.Errorf("a token refused right after the sign-in: %v, want ErrNodesDisagree", err)
	}
	if _, err := a.CreateOwnToken(t.Context(), "web@pve", "wrong", "cluster", "c"); !errors.Is(err, ErrAuthentication) || errors.Is(err, ErrNodesDisagree) {
		t.Errorf("a refused sign-in: %v", err)
	}
}

// A replacement token is made beside the others and checked by signing in with it. One that does not
// sign in is deleted again.
func TestReplaceUpgraderToken(t *testing.T) {
	t.Parallel()
	f := &fakeUsersAPI{users: map[string]bool{"upgrader@pve": true}}
	a := f.accounts(t)
	spec := *testUpgrader
	spec.Token = "apply-2"
	got, err := a.ReplaceUpgraderToken(t.Context(), alice, &spec)
	if err != nil || got != "upgrader@pve!apply-2=5ec2e7" {
		t.Fatalf("token = %q, %v", got, err)
	}
	want := []string{"POST /access/users/upgrader@pve/token/apply-2 comment=for+upgrades&privsep=0", "GET /access/permissions"}
	if !slices.Equal(f.changes, want) {
		t.Fatalf("calls = %q", f.changes)
	}

	f = &fakeUsersAPI{users: map[string]bool{"upgrader@pve": true}, failSignIn: true}
	a = f.accounts(t)
	if _, err := a.ReplaceUpgraderToken(t.Context(), alice, &spec); err == nil {
		t.Fatal("a token that does not sign in was returned")
	}
	if last := f.changes[len(f.changes)-1]; last != "DELETE /access/users/upgrader@pve/token/apply-2" {
		t.Fatalf("calls = %q", f.changes)
	}
}

// A user whose token Proxmox VE refused is not left behind without one.
func TestCreateUpgraderLeavesNoUserWhenItFails(t *testing.T) {
	t.Parallel()
	f := &fakeUsersAPI{users: map[string]bool{}, failToken: true}
	a := f.accounts(t)
	if _, err := a.CreateUpgrader(t.Context(), alice, testUpgrader); err == nil {
		t.Fatal("a token made where Proxmox VE refused it")
	}
	if f.users["upgrader@pve"] {
		t.Fatal("the user stayed without its token")
	}
}

func TestListTokensTellsAnAbsentUserFromARefusal(t *testing.T) {
	t.Parallel()
	for _, admin := range []*Ticket{alice, {Username: "root@pam", Ticket: "PVE:root@pam:1", CSRF: "csrf"}} {
		f := &fakeUsersAPI{users: map[string]bool{}}
		a := f.accounts(t)
		if _, err := a.ListTokens(t.Context(), admin, testUpgrader.User); !IsNoSuchUser(err) {
			t.Fatalf("%s listing an absent user's tokens: %v", admin.Username, err)
		}
		if _, err := a.CreateUpgrader(t.Context(), admin, testUpgrader); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ListTokens(t.Context(), admin, testUpgrader.User); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeUsersAPI{users: map[string]bool{testUpgrader.User: true}, refuseUsers: true}
	if _, err := f.accounts(t).ListTokens(t.Context(), alice, testUpgrader.User); !errors.Is(err, ErrForbidden) || IsNoSuchUser(err) {
		t.Fatalf("a refusal: %v", err)
	}
}
