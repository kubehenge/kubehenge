package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	fakeCookie   = "__Host-kubehenge-session"
	fakeCSRF     = "csrf-token"
	fakePassword = "the password"
)

type fakeInterface struct {
	t         *testing.T
	srv       *httptest.Server
	loginFile string

	mu               sync.Mutex
	user             string
	token            string
	bodies           map[string]map[string]any
	cancelled        bool
	tokenRefused     atomic.Bool
	sessions         map[string]bool
	ended            []string
	signIns          int
	signOuts         int
	setups           int
	moved            int
	busy             string
	stamps           []string
	setupDown        bool
	client           string
	form             certificateForm
	ca               bool
	acme             []string
	failPolls        int
	failSetups       int
	upgradeStatuses  []string
	upgradeReads     int
	failUpgrades     int
	upgradeEndsLogin bool
	upgradeHolds     int
}

func (f *fakeInterface) upgrades(w http.ResponseWriter, _ *http.Request) {
	f.upgradeReads++
	if f.upgradeReads > 1 && f.upgradeEndsLogin {
		answer(w, http.StatusUnauthorized, `{"error":"not signed in"}`)
		return
	}
	if f.upgradeReads > 1 && f.failUpgrades > 0 {
		f.failUpgrades--
		answer(w, http.StatusBadGateway, `{"error":"bad gateway"}`)
		return
	}
	if f.upgradeReads > 1 && f.upgradeHolds > 0 {
		f.upgradeHolds--
		w.Header().Set(versionHeader, "0.1.0")
		answer(w, http.StatusUnauthorized, `{"error":"Kubehenge is upgrading. Try again once it finishes"}`)
		return
	}
	if f.upgradeReads > 1 && len(f.upgradeStatuses) > 0 {
		answer(w, http.StatusOK, `{"status":`+f.upgradeStatuses[min(f.upgradeReads-2, len(f.upgradeStatuses)-1)]+`}`)
		return
	}
	answer(w, http.StatusOK, `{"appliance":true,"version":"0.1.0","available":["0.2.0"],"status":{"state":"failed","from":"0.1.0","to":"0.2.0",
			"time":"2027-03-01T12:00:00Z","rolledBack":true,
			"error":"release 0.2.0 did not start: the interface did not answer within 2m0s; rolled back to 0.1.0"},
			"management":{"possible":true,"failed":"Off: libpve-access-control is too old: pve2 has 9.2.0. Update it to 9.2.1 or newer."}}`)
}

func newFakeInterface(t *testing.T) *fakeInterface {
	t.Helper()
	f := &fakeInterface{
		t:         t,
		loginFile: filepath.Join(t.TempDir(), "login.json"),
		bodies:    map[string]map[string]any{},
		sessions:  map[string]bool{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", f.signIn)
	mux.HandleFunc("DELETE /api/session", f.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(fakeCookie); err == nil {
			delete(f.sessions, c.Value)
			f.ended = append(f.ended, c.Value)
		}
		f.signOuts++
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/session", f.signedIn(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{}`)
	}))
	mux.HandleFunc("GET /api/clusters", f.signedIn(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{"clusters":[]}`)
	}))
	mux.HandleFunc("GET /api/tokens", f.signedIn(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{"user":"dev@pve","tokens":[{"name":"ci","comment":"pipeline","expires":"2027-12-02T10:00:00Z","privsep":true},{"name":"all","privsep":false}]}`)
	}))
	mux.HandleFunc("POST /api/tokens", f.signedIn(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusCreated, `{"id":"dev@pve!ci","secret":"0f1e2d3c","privsep":true}`)
	}))
	mux.HandleFunc("DELETE /api/tokens/{name}", f.signedIn(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/appliance/upgrades", f.admin(f.upgrades))
	mux.HandleFunc("GET /api/upgrade", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{"version":"0.1.0","state":"updating","to":"0.2.0","step":"Download the release"}`)
	})
	mux.HandleFunc("GET /api/appliance/reboot-ready", f.admin(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("node") {
		case "pve2":
			answer(w, http.StatusOK, `{"ready":true,"answer":{"node":"pve2","ready":false,"blocker":"team-a/web: stopping pve2 would leave 1 of 3 etcd members, and its quorum is 2 (web-cp-0, web-cp-1)"}}`)
		case "":
			answer(w, http.StatusOK, `{"ready":false,"blocker":"management: etcd member kubehenge-cp-1 on pve2 is not healthy: its node is not ready",
				"answer":{"ready":false,"blocker":"management: etcd member kubehenge-cp-1 on pve2 is not healthy: its node is not ready"}}`)
		default:
			answer(w, http.StatusOK, `{"ready":true,"answer":{"node":"pve1","ready":true}}`)
		}
	}))
	mux.HandleFunc("POST /api/appliance/upgrades", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	mux.HandleFunc("GET /api/appliance/etcd-backups", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		if f.failPolls > 0 && f.bodies["POST /api/appliance/etcd-backups/snapshots"] != nil {
			f.failPolls--
			answer(w, http.StatusBadGateway, `{"error":"bad gateway"}`)
			return
		}
		last := "20270301T120000Z-v1.37.1.db.age"
		if f.bodies["POST /api/appliance/etcd-backups/snapshots"] != nil {
			last = "20270301T130000Z-v1.37.1.db.age"
		}
		answer(w, http.StatusOK, `{"settings":{"target":"s3","everyHours":6,"keep":2,"since":"2027-03-01T11:00:00Z"},
			"last":{"name":"`+last+`","time":"2027-03-01T12:00:00Z"},"next":"2027-03-01T18:00:00Z"}`)
	}))
	mux.HandleFunc("PUT /api/appliance/etcd-backups", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{"settings":{"target":"s3","everyHours":4,"keep":3,"since":"2027-03-01T11:00:00Z"}}`)
	}))
	mux.HandleFunc("POST /api/appliance/etcd-backups/snapshots", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusAccepted, `{"taking":true}`)
	}))
	mux.HandleFunc("GET /api/appliance/etcd-backups/snapshots", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{"snapshots":[{"name":"20270301T120000Z-v1.37.1.db.age","time":"2027-03-01T12:00:00Z",
			"kubernetesVersion":"v1.37.1","size":37482528}]}`)
	}))
	mux.HandleFunc("POST /api/appliance/etcd-backups/snapshots/{name}/restore", f.admin(func(w http.ResponseWriter, r *http.Request) {
		if f.bodies[r.Method+" "+r.URL.Path]["passphrase"] != "right" {
			answer(w, http.StatusForbidden, `{"error":"wrong passphrase"}`)
			return
		}
		answer(w, http.StatusAccepted, `{}`)
	}))
	mux.HandleFunc("POST /api/appliance/etcd-backups/recover", f.admin(func(w http.ResponseWriter, r *http.Request) {
		if f.bodies[r.Method+" "+r.URL.Path]["passphrase"] != "right" {
			answer(w, http.StatusForbidden, `{"error":"wrong passphrase"}`)
			return
		}
		answer(w, http.StatusAccepted, `{}`)
	}))
	for _, path := range []string{"/api/appliance/export", "/api/appliance/etcd-backups/key", "/api/setup/reconnect"} {
		mux.HandleFunc("POST "+path, f.admin(func(w http.ResponseWriter, _ *http.Request) {
			answer(w, http.StatusOK, "file")
		}))
	}
	mux.HandleFunc("POST /api/setup/take-over", f.admin(func(w http.ResponseWriter, r *http.Request) {
		if f.bodies[r.Method+" "+r.URL.Path]["passphrase"] != "right" {
			answer(w, http.StatusForbidden, `{"error":"wrong passphrase"}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/setup/cancel", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		again := f.cancelled
		f.cancelled = true
		if again {
			answer(w, http.StatusConflict, `{"error":"no apply or removal of the management cluster is running"}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("PUT /api/setup/state-passphrase", f.admin(func(w http.ResponseWriter, r *http.Request) {
		body := f.bodies[r.Method+" "+r.URL.Path]
		if fmt.Sprint(body["required"]) != "true" && body["passphrase"] != "right" {
			answer(w, http.StatusForbidden, `{"error":"wrong passphrase"}`)
			return
		}
		answer(w, http.StatusOK, `{}`)
	}))
	mux.HandleFunc("PUT /api/appliance/upgrades/management", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{"on":true}`)
	}))
	mux.HandleFunc("POST /api/appliance/upgrades/management/token", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		if f.tokenRefused.Load() {
			answer(w, http.StatusBadGateway, `{"error":"the new API token does not sign in"}`)
			return
		}
		answer(w, http.StatusOK, `{"on":true}`)
	}))
	mux.HandleFunc("DELETE /api/appliance/upgrades/management", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `{"on":false}`)
	}))
	mux.HandleFunc("GET /api/notifications", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `[{"kind":"notify-webhook","at":"2027-03-01T12:00:00Z","title":"web: VM paused"},{"kind":"notify-ntfy"},
			{"kind":"notify-email","at":"2027-03-01T12:00:00Z","title":"web: VM paused","error":"signing in: 535 bad credentials"}]`)
	}))
	mux.HandleFunc("POST /api/notifications/test", f.admin(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, `[{"kind":"notify-webhook","at":"2027-03-01T12:05:00Z","title":"Kubehenge test"},
			{"kind":"notify-email","at":"2027-03-01T12:05:00Z","title":"Kubehenge test","error":"signing in: 535 bad credentials"}]`)
	}))
	mux.HandleFunc("GET /api/credentials/{purpose}", f.admin(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("purpose") == "notify-ntfy" {
			answer(w, http.StatusOK, `{"purpose":"notify-ntfy","set":true,"setBy":"admin@pve","setAt":"2027-03-01T12:00:00Z","canChange":true}`)
			return
		}
		answer(w, http.StatusOK, `{"purpose":"`+r.PathValue("purpose")+`","set":false,"canChange":true}`)
	}))
	mux.HandleFunc("PUT /api/credentials/{purpose}", f.admin(func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusOK, `{}`) }))
	mux.HandleFunc("DELETE /api/credentials/{purpose}", f.admin(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	mux.HandleFunc("GET /api/activity", f.admin(func(w http.ResponseWriter, r *http.Request) {
		days := "7"
		if r.URL.Query().Get("days") == "3" {
			days = "3"
		}
		answer(w, http.StatusOK, `{"entries":[{"at":"2027-03-01T12:00:00Z","user":"admin@pve","what":"changed cluster",
			"cluster":"default/web","details":{"requestId":"ab12"},"changes":[{"name":"egress proxy no proxy","was":"a\nb","is":"c","cut":true}],"more":30},{"at":"2027-03-01T11:00:00Z","user":"mallory@pve",
			"what":"sign-in\b refused","details":{"address":"10.0.0.9"}},{"at":"2027-03-01T10:00:00Z","user":"bob@pve",
			"what":"headlamp sign-in","failed":true}],"days":"`+days+`"}`)
	}))
	mux.HandleFunc("GET /api/clusters/{namespace}/{name}/activity", f.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") != "web" || r.URL.Query().Get("days") != "30" {
			answer(w, http.StatusNotFound, `{"error":"no such cluster"}`)
			return
		}
		answer(w, http.StatusOK, `{"entries":[]}`)
	}))
	const saved = `"appliance":true,"allowed":true,"settings":{"bridge":"vmbr0","timeZone":"Europe/Zurich","siteBundle":"stale","proxy":{"url":"http://p.example:3128","user":"u","passwordSet":true}}`
	mux.HandleFunc("GET /api/setup", f.admin(f.setup(saved)))
	mux.HandleFunc("POST /api/setup", f.admin(func(w http.ResponseWriter, r *http.Request) {
		f.stamps = append(f.stamps, r.Header.Get(settingsHeader))
		if f.moved > 0 {
			f.moved--
			answer(w, http.StatusPreconditionFailed, `{"error":"the management settings changed meanwhile. Reload and try again"}`)
			return
		}
		if strings.Contains(field(savedBody(f), "siteCA"), "UNCHAINED") {
			answer(w, http.StatusUnprocessableEntity, `{"error":"Site CA: host.example: no chain from the certificate CN=host.example to the Site CA, as CN=Inspect Intermediate is unknown. Add the intermediates the host does not present."}`)
			return
		}
		if siteCA := field(savedBody(f), "siteCA"); strings.Contains(siteCA, "UNROOTED") && !strings.Contains(siteCA, "PRESENTED") {
			answer(w, http.StatusUnprocessableEntity, `{"error":"Site CA: host.example: Chain ends at \"CN=Inspect Root\" (SHA-256 AB:CD). Add that root to the Site CA.",`+
				`"missingRoots":[{"name":"Inspect Root","pem":"-----BEGIN CERTIFICATE-----\nPRESENTED\n-----END CERTIFICATE-----\n"}]}`)
			return
		}
		if field(savedBody(f), "timeZone") == "Mars/Base" {
			answer(w, http.StatusUnprocessableEntity, `{"error":"Time zone: Mars/Base is not an IANA time zone"}`)
			return
		}
		answer(w, http.StatusAccepted, `{}`)
	}))
	f.certificateRoutes(mux)
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeInterface) setup(saved string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if f.failSetups > 0 {
			f.failSetups--
			answer(w, http.StatusBadGateway, `{"error":"bad gateway"}`)
			return
		}
		f.setups++
		if f.setupDown {
			answer(w, http.StatusInternalServerError, `{"error":"down"}`)
			return
		}
		versioned := saved + `,"settingsStamp":"read-` + strconv.Itoa(f.setups) + `","busyClusters":` + cmp.Or(f.busy, "[]")
		if f.setups == 1 {
			answer(w, http.StatusOK, `{`+versioned+`,"job":{"kind":"etcd-restore","state":"running","log":["Restoring"],"lines":1}}`)
			return
		}
		answer(w, http.StatusOK, `{`+versioned+`,"job":{"kind":"etcd-restore","state":"succeeded","log":["The snapshot matches its checksum","etcd runs"],"lines":3}}`)
	}
}

func (f *fakeInterface) signIn(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		answer(w, http.StatusBadRequest, `{"error":"not JSON"}`)
		return
	}
	if req["password"] != fakePassword {
		answer(w, http.StatusUnauthorized, `{"error":"sign-in failed: check the user name, password and realm"}`)
		return
	}
	f.mu.Lock()
	f.user = req["username"]
	f.client = r.Header.Get("X-Kubehenge-Client")
	f.signIns++
	id := fmt.Sprintf("session-%d", f.signIns)
	f.sessions[id] = true
	f.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: fakeCookie, Value: id, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	answer(w, http.StatusOK, `{"user":"`+req["username"]+`","csrf":"`+fakeCSRF+`"}`)
}

func (f *fakeInterface) state() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("signed in %v, ended %v", slices.Sorted(maps.Keys(f.sessions)), f.ended)
}

func (f *fakeInterface) signedInAs(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[id]
}

func (f *fakeInterface) signedIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		byToken := f.token != "" && r.Header.Get("Authorization") == "PVEAPIToken="+f.token
		if c, err := r.Cookie(fakeCookie); !byToken && (err != nil || !f.signedInAs(c.Value)) {
			answer(w, http.StatusUnauthorized, `{"error":"not signed in"}`)
			return
		}
		if !byToken && r.Method != http.MethodGet && r.Header.Get("X-Kubehenge-Csrf") != fakeCSRF {
			answer(w, http.StatusForbidden, `{"error":"missing or wrong CSRF token"}`)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		var body map[string]any
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") || json.NewDecoder(r.Body).Decode(&body) != nil {
			body = map[string]any{}
		}
		f.bodies[r.Method+" "+r.URL.Path] = body
		next(w, r)
	}
}

func (f *fakeInterface) admin(next http.HandlerFunc) http.HandlerFunc {
	return f.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if f.user != "admin@pve" {
			answer(w, http.StatusForbidden, `{"error":"`+f.user+` needs Sys.Modify on /"}`)
			return
		}
		next(w, r)
	})
}

func answer(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (f *fakeInterface) run(args ...string) (string, error) {
	f.t.Helper()
	return runIn(f.t, f.loginFile, args...)
}

func (f *fakeInterface) login(user, password string) error {
	f.t.Helper()
	_, err := f.run("login", f.srv.URL, "--ca", f.certFile(), "--user", user, "--password-file", writeTemp(f.t, password))
	return err
}

func (f *fakeInterface) certFile() string {
	f.t.Helper()
	cert := filepath.Join(f.t.TempDir(), "tls.crt")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw}), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return cert
}

func (f *fakeInterface) args(user string, rest ...string) []string {
	f.t.Helper()
	if err := f.login(user, fakePassword); err != nil {
		f.t.Fatal(err)
	}
	return append([]string{"appliance"}, rest...)
}

func TestApplianceUpgradesSayARollBackAndWhy(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "upgrades")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Installed     0.1.0", "Available     0.2.0",
		"Management    Off: libpve-access-control is too old: pve2 has 9.2.0. Update it to 9.2.1 or newer.",
		"Last upgrade  to 0.2.0 rolled back to 0.1.0, 2027-03-01T12:00:00Z",
		"Reason        release 0.2.0 did not start: the interface did not answer within 2m0s; rolled back to 0.1.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if f.signOuts != 0 {
		t.Errorf("a command signed out, so the login ended with it: %d", f.signOuts)
	}
	out, err = f.run(f.args("admin@pve", "upgrades", "-o", "json")...)
	if err != nil || !json.Valid([]byte(out)) || !strings.Contains(out, `"rolledBack":true`) {
		t.Errorf("-o json: %v\n%s", err, out)
	}
	if _, err := f.run(f.args("admin@pve", "upgrade", "0.2.0", "--no-wait")...); err != nil {
		t.Fatal(err)
	}
	if got := f.bodies["POST /api/appliance/upgrades"]["version"]; got != "0.2.0" {
		t.Errorf("upgrade asked for %v", got)
	}
}

func TestApplianceUpgradeWaitsForItsOwnRelease(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.upgradeStatuses = []string{
		`{"state":"succeeded","from":"0.1.0","to":"0.1.1","time":"2027-03-01T12:01:00Z"}`,
		`{"state":"failed","from":"0.1.1","to":"0.2.0","time":"2027-03-01T12:02:00Z","error":"no room"}`,
	}
	_, err := f.run(f.args("admin@pve", "upgrade", "v0.2.0")...)
	if err == nil || err.Error() != "the upgrade to 0.2.0 failed: no room" {
		t.Errorf("upgrade = %v", err)
	}
}

func TestApplianceRefusalsAreTheInterfaces(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	for _, c := range []struct {
		user string
		args []string
		want string
	}{
		{"user@pve", []string{"etcd-backups"}, "user@pve needs Sys.Modify on /"},
		{"user@pve", []string{"upgrades"}, "user@pve needs Sys.Modify on /"},
		{"admin@pve", []string{"etcd-backups", "restore", "20270301T120000Z-v1.37.1.db.age", "--passphrase-file", writeTemp(t, "wrong")}, "wrong passphrase"},
	} {
		if _, err := f.run(f.args(c.user, c.args...)...); err == nil || err.Error() != c.want {
			t.Errorf("%v: %v, want %q", c.args[0], err, c.want)
		}
	}
	if err := f.login("admin@pve", "not it"); err == nil || err.Error() != "sign-in failed: check the user name, password and realm" {
		t.Errorf("a wrong password: %v", err)
	}
	if _, err := newFakeInterface(t).run("appliance", "etcd-backups"); err == nil || err.Error() != notLoggedIn {
		t.Errorf("without a login: %v", err)
	}
}

func TestApplianceReadyForReboot(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "ready-for-reboot", "--node", "pve1")...)
	if err != nil || out != "Ready to reboot pve1\n" {
		t.Errorf("a node that may go: %v\n%s", err, out)
	}
	_, err = f.run(f.args("admin@pve", "ready-for-reboot", "--node", "pve2")...)
	if !errors.Is(err, errNotReadyForReboot) || !strings.Contains(err.Error(), "team-a/web: stopping pve2 would leave 1 of 3 etcd members") {
		t.Errorf("a node that holds a quorum: %v", err)
	}
	_, err = f.run(f.args("admin@pve", "ready-for-reboot")...)
	if !errors.Is(err, errNotReadyForReboot) || !strings.Contains(err.Error(), "management: etcd member kubehenge-cp-1 on pve2 is not healthy") {
		t.Errorf("a member down: %v", err)
	}
	if _, err = f.run(f.args("user@pve", "ready-for-reboot")...); err == nil || err.Error() != "user@pve needs Sys.Modify on /" {
		t.Errorf("a user without privileges: %v", err)
	}
}

func TestApplianceEtcdBackupsTakeAsksAgainAfterAFailedPoll(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.failPolls = 2
	out, err := f.run(f.args("admin@pve", "etcd-backups", "take")...)
	if err != nil || out != "Taken: 20270301T130000Z-v1.37.1.db.age\n" {
		t.Errorf("take: %v\n%s", err, out)
	}
}

func TestApplianceEtcdBackupsRestoreRidesOutAFailedPoll(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.failSetups = 1
	out, err := f.run(f.args("admin@pve", "etcd-backups", "restore", "20270301T120000Z-v1.37.1.db.age", "--passphrase-file", writeTemp(t, "right"))...)
	if err != nil || !strings.HasSuffix(out, "Restored from 20270301T120000Z-v1.37.1.db.age\n") {
		t.Errorf("restore: %v\n%s", err, out)
	}
}

func TestApplianceEtcdBackupsRestoreStopsAtTheTimeout(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	_, err := f.run(f.args("admin@pve", "etcd-backups", "restore", "20270301T120000Z-v1.37.1.db.age", "--passphrase-file", writeTemp(t, "right"), "--timeout", "1ms")...)
	if err == nil || !strings.Contains(err.Error(), "which goes on in the appliance") || !strings.Contains(err.Error(), "did not end within 1ms") {
		t.Errorf("restore = %v, want it to say the run goes on", err)
	}
}

func TestApplianceEtcdBackupsRestorePrintsItsLogOnStandardError(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	root := NewRoot()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(f.args("admin@pve", "etcd-backups", "restore", "20270301T120000Z-v1.37.1.db.age", "--passphrase-file", writeTemp(t, "right")))
	if err := Execute(context.WithValue(t.Context(), loginFileKey{}, f.loginFile), root); err != nil {
		t.Fatal(err)
	}
	if out.String() != "Restored from 20270301T120000Z-v1.37.1.db.age\n" || errOut.String() != "Restoring\nThe snapshot matches its checksum\netcd runs\n" {
		t.Errorf("stdout %q, stderr %q", out.String(), errOut.String())
	}
}

func TestApplianceEtcdBackupsTakeSaysTheSnapshotGoesOn(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.failPolls = 100
	_, err := f.run(f.args("admin@pve", "etcd-backups", "take")...)
	if err == nil || !strings.Contains(err.Error(), "goes on in the appliance") {
		t.Errorf("take = %v, want it to say the snapshot goes on", err)
	}
}

func TestApplianceEtcdBackups(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "etcd-backups")...)
	if err != nil || !strings.Contains(out, "Schedule       every 6 h, newest 2 kept") || !strings.Contains(out, "Last snapshot  20270301T120000Z-v1.37.1.db.age") {
		t.Errorf("status: %v\n%s", err, out)
	}
	out, err = f.run(f.args("admin@pve", "etcd-backups", "snapshots")...)
	if err != nil || !strings.Contains(out, "20270301T120000Z-v1.37.1.db.age  2027-03-01T12:00:00Z  v1.37.1     37482528") {
		t.Errorf("snapshots: %v\n%s", err, out)
	}
	out, err = f.run(f.args("admin@pve", "etcd-backups", "take")...)
	if err != nil || out != "Taken: 20270301T130000Z-v1.37.1.db.age\n" {
		t.Errorf("take: %v\n%s", err, out)
	}
	out, err = f.run(f.args("admin@pve", "etcd-backups", "set-up", "--target", "s3", "--every-hours", "4", "--keep", "3",
		"--access-key-id", "key", "--secret-access-key-file", writeTemp(t, "secret"), "--passphrase-file", writeTemp(t, "right"))...)
	if err != nil || !strings.Contains(out, "every 4 h, newest 3 kept") {
		t.Errorf("set-up: %v\n%s", err, out)
	}
	want := map[string]any{"target": "s3", "everyHours": 4.0, "keep": 3.0, "accessKeyID": "key", "secretAccessKey": "secret", "passphrase": "right"}
	got := f.bodies["PUT /api/appliance/etcd-backups"]
	for k, v := range want {
		if got[k] != v {
			t.Errorf("set-up sent %s = %v, want %v", k, got[k], v)
		}
	}
	out, err = f.run(f.args("admin@pve", "etcd-backups", "restore", "20270301T120000Z-v1.37.1.db.age", "--passphrase-file", writeTemp(t, "right"))...)
	wantOut := "Restoring\nThe snapshot matches its checksum\netcd runs\nRestored from 20270301T120000Z-v1.37.1.db.age\n"
	if err != nil || out != wantOut {
		t.Errorf("restore: %v\n%q\nwant %q", err, out, wantOut)
	}
	if got, ok := f.bodies["POST /api/appliance/etcd-backups/snapshots/20270301T120000Z-v1.37.1.db.age/restore"]["confirm"].(bool); !ok || got {
		t.Errorf("restore without --yes sent confirm %v", got)
	}
	if _, err = f.run(f.args("admin@pve", "etcd-backups", "restore", "20270301T120000Z-v1.37.1.db.age", "--yes", "--passphrase-file", writeTemp(t, "right"))...); err != nil {
		t.Errorf("restore --yes: %v", err)
	}
	if got, ok := f.bodies["POST /api/appliance/etcd-backups/snapshots/20270301T120000Z-v1.37.1.db.age/restore"]["confirm"].(bool); !ok || !got {
		t.Errorf("restore --yes sent confirm %v", got)
	}
}

func TestApplianceRestoreWaitEndsEarly(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	f.setupDown = true
	_, err := f.run(f.args("admin@pve", "etcd-backups", "restore", "20270301T120000Z-v1.37.1.db.age", "--passphrase-file", writeTemp(t, "right"), "--timeout", "1s")...)
	if err == nil || !strings.Contains(err.Error(), "goes on in the appliance") || !strings.Contains(err.Error(), "Runs page") {
		t.Errorf("restore with a failing status read: %v", err)
	}
}

func TestApplianceEtcdBackupsRecover(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "etcd-backups", "recover", "20270301T120000Z-v1.37.1.db.age", "--passphrase-file", writeTemp(t, "right"))...); err == nil {
		t.Error("recover took a snapshot's name")
	}
	if _, err := f.run(f.args("admin@pve", "etcd-backups", "recover", "--passphrase-file", writeTemp(t, "wrong"))...); err == nil || !strings.Contains(err.Error(), "wrong passphrase") {
		t.Errorf("a wrong passphrase: %v", err)
	}
	out, err := f.run(f.args("admin@pve", "etcd-backups", "recover", "--passphrase-file", writeTemp(t, "right"))...)
	if err != nil || !strings.HasSuffix(out, "Recovered the management cluster\n") {
		t.Errorf("recover: %v\n%s", err, out)
	}
	if got := f.bodies["POST /api/appliance/etcd-backups/recover"]; !maps.Equal(got, map[string]any{"passphrase": "right"}) {
		t.Errorf("recover sent %v, and the interface refuses a field it does not know", got)
	}
}

func TestApplianceEtcdBackupsRecoverSendsTheNodes(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "etcd-backups", "recover", "--nodes", "pve1,pve2", "--passphrase-file", writeTemp(t, "right"))...); err != nil {
		t.Fatal(err)
	}
	got, ok := f.bodies["POST /api/appliance/etcd-backups/recover"]["nodes"].([]any)
	if !ok || len(got) != 2 || got[0] != "pve1" || got[1] != "pve2" {
		t.Errorf("recover sent nodes %v", got)
	}
	if _, sent := f.bodies["POST /api/appliance/etcd-backups/recover"]["confirm"]; sent {
		t.Error("recover sent confirm, which the interface refuses as an unknown field")
	}
}

func TestApplianceEtcdBackupsShowTheVolume(t *testing.T) {
	t.Parallel()
	last := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	v := &appliance.EtcdBackupStatus{
		Volume: &appliance.VolumeBackupStatus{
			Claim: "kubehenge-system/kubehenge-backups",
			Last:  &provisioner.EtcdSnapshot{Name: "20270301T120000Z-v1.37.2.db.age", Time: last},
			Copy:  &appliance.BackupCopy{Snapshot: "20270301T120000Z-v1.37.2.db.age", Bytes: 3 << 20, Cap: 1 << 30},
		},
		Where: &appliance.BackupSummary{Where: []string{"backup volume kubehenge-system/kubehenge-backups", "appliance copy"}, Last: &last, Error: "backup volume: unreachable"},
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := printBackups(cmd, v); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"backup volume kubehenge-system/kubehenge-backups, appliance copy", "2027-03-01T12:00:00Z",
		"backup volume: unreachable", "20270301T120000Z-v1.37.2.db.age, 3 of 1024 MiB",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the status lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Off") {
		t.Errorf("backups on the volume show as off:\n%s", out.String())
	}
}

func TestApplianceTakeOver(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "take-over", "--passphrase-file", writeTemp(t, "right"))...); err == nil || !strings.Contains(err.Error(), "Give --overwrite") {
		t.Errorf("without --overwrite: %v", err)
	}
	if _, err := f.run(f.args("admin@pve", "take-over", "--overwrite", "--passphrase-file", writeTemp(t, "wrong"))...); err == nil || err.Error() != "wrong passphrase" {
		t.Errorf("wrong passphrase: %v", err)
	}
	out, err := f.run(f.args("admin@pve", "take-over", "--overwrite", "--passphrase-file", writeTemp(t, "right"))...)
	if err != nil || out != "Taken over. The next apply brings the management cluster to this state\n" {
		t.Errorf("take-over: %v\n%q", err, out)
	}
}

func TestApplianceCancel(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "cancel")...)
	if err != nil || !strings.HasPrefix(out, "Cancelling.") {
		t.Errorf("cancel: %v\n%q", err, out)
	}
	if _, err := f.run(f.args("admin@pve", "cancel")...); err == nil || !strings.Contains(err.Error(), "no apply or removal") {
		t.Errorf("cancel with nothing running: %v", err)
	}
}

func TestApplianceRecovery(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	root := NewRoot()
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(f.args("admin@pve", "export", "-f", filepath.Join(dir, "export.age")))
	err := Execute(context.WithValue(t.Context(), loginFileKey{}, f.loginFile), root)
	made := fmt.Sprint(f.bodies["POST /api/appliance/export"]["exportPassphrase"])
	if err != nil || len(made) < appliance.MinPassphrase || strings.Contains(stdout.String(), made) || !strings.HasSuffix(stderr.String(), made+"\n") {
		t.Errorf("export: %v, sent %q\nstdout %q\nstderr %q", err, made, &stdout, &stderr)
	}
	saved := filepath.Join(dir, "key.txt")
	if _, err = f.run(f.args("admin@pve", "etcd-backups", "key", "-f", saved)...); err != nil {
		t.Fatal(err)
	}
	if raw, readErr := os.ReadFile(saved); readErr != nil || string(raw) != "file" { //nolint:gosec // the test's own temporary file
		t.Errorf("the key: %q, %v", raw, readErr)
	}
	_, err = f.run(f.args("admin@pve", "reconnect", "--passphrase-file", writeTemp(t, "right"))...)
	if sent := f.bodies["POST /api/setup/reconnect"]; err != nil || sent["passphrase"] != "right" {
		t.Errorf("reconnect: %v %v", err, sent)
	}
}

func TestApplianceStatePassphrase(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "state-passphrase")...); err == nil || err.Error() != "give --require or --off" {
		t.Errorf("neither: %v", err)
	}
	out, err := f.run(f.args("admin@pve", "state-passphrase", "--require", "--new-passphrase-file", writeTemp(t, "new"))...)
	sent := f.bodies["PUT /api/setup/state-passphrase"]
	if err != nil || !strings.HasPrefix(out, "Required.") || fmt.Sprint(sent["required"]) != "true" || sent["newPassphrase"] != "new" {
		t.Errorf("require: %v %v\n%q", err, sent, out)
	}
	if _, err = f.run(f.args("admin@pve", "state-passphrase", "--off", "--passphrase-file", writeTemp(t, "wrong"))...); err == nil || err.Error() != "wrong passphrase" {
		t.Errorf("off with a wrong passphrase: %v", err)
	}
	out, err = f.run(f.args("admin@pve", "state-passphrase", "--off", "--passphrase-file", writeTemp(t, "right"))...)
	if err != nil || out != "The appliance keeps the state's key again. The old key still opens older exports and backups\n" {
		t.Errorf("off: %v\n%q", err, out)
	}
}

func TestApplianceManagementUpgrades(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if _, err := f.run(f.args("admin@pve", "management-upgrades")...); err == nil || err.Error() != "give --on, --off or --new-token" {
		t.Errorf("neither: %v", err)
	}
	out, err := f.run(f.args("admin@pve", "management-upgrades", "--on")...)
	if sent := f.bodies["PUT /api/appliance/upgrades/management"]; err != nil || !strings.HasPrefix(out, "On.") || sent["passphrase"] != "" {
		t.Errorf("on: %v %v\n%q", err, sent, out)
	}
	out, err = f.run(f.args("admin@pve", "management-upgrades", "--on", "--passphrase-file", writeTemp(t, "right"))...)
	if sent := f.bodies["PUT /api/appliance/upgrades/management"]; err != nil || !strings.HasPrefix(out, "On.") || sent["passphrase"] != "right" {
		t.Errorf("on with a passphrase: %v %v\n%q", err, sent, out)
	}
	if out, err = f.run(f.args("admin@pve", "management-upgrades", "--off")...); err != nil || !strings.HasPrefix(out, "Off.") {
		t.Errorf("off: %v\n%q", err, out)
	}
	if out, err = f.run(f.args("admin@pve", "management-upgrades", "--new-token")...); err != nil || !strings.HasPrefix(out, "New token.") {
		t.Errorf("new token: %v\n%q", err, out)
	}
	if _, err = f.run(f.args("admin@pve", "management-upgrades", "--new-token", "--on")...); err == nil {
		t.Error("a new token with --on")
	}
	f.tokenRefused.Store(true)
	if _, err = f.run(f.args("admin@pve", "management-upgrades", "--new-token")...); err == nil || !strings.Contains(err.Error(), "does not sign in") {
		t.Errorf("a refused new token: %v", err)
	}
}

func TestApplianceNotifications(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "notifications")...)
	for _, want := range []string{
		"Webhook  sent 2027-03-01T12:00:00Z: web: VM paused",
		"ntfy     nothing sent",
		"Email    failed 2027-03-01T12:00:00Z: web: VM paused (signing in: 535 bad credentials)",
	} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("notifications: %v, output lacks %q:\n%s", err, want, out)
		}
	}
	out, err = f.run(f.args("admin@pve", "notifications", "test")...)
	if err == nil || err.Error() != "Email did not take the test" || !strings.Contains(out, "Webhook  sent 2027-03-01T12:05:00Z: Kubehenge test") {
		t.Errorf("test: %v\n%s", err, out)
	}
	if _, err := f.run(f.args("user@pve", "notifications", "test")...); err == nil || err.Error() != "user@pve needs Sys.Modify on /" {
		t.Errorf("test as user@pve: %v", err)
	}
}

func TestApplianceActivity(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	out, err := f.run(f.args("admin@pve", "activity")...)
	if err != nil || strings.Contains(out, "2027-03-01T") || !strings.Contains(out, " Mar, ") ||
		!strings.Contains(out, "changed cluster") || !strings.Contains(out, "headlamp sign-in (failed)") ||
		!strings.Contains(out, "egress proxy no proxy (cut)\nwas:\n  a\n  b\nis:\n  c\nand 30 more settings\n") || strings.Contains(out, "\b") {
		t.Errorf("activity: %v\n%q", err, out)
	}
	out, err = f.run(f.args("admin@pve", "activity", "-o", "json", "--days", "3")...)
	if err != nil || !strings.Contains(out, `"days":"3"`) {
		t.Errorf("activity -o json --days 3: %v\n%s", err, out)
	}
	out, err = f.run(f.args("user@pve", "activity", "--cluster", "default/web", "--days", "30")...)
	if err != nil || out != "Nothing done\n" {
		t.Errorf("a cluster's activity: %v\n%q", err, out)
	}
	if _, err := f.run(f.args("user@pve", "activity", "--cluster", "web")...); err == nil || !strings.Contains(err.Error(), "namespace/name") {
		t.Errorf("--cluster without a namespace: %v", err)
	}
	if _, err := f.run(f.args("user@pve", "activity")...); err == nil {
		t.Error("the appliance's activity was shown to a user who may not look after it")
	}
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte(content+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBackupStatusWarnsWhenTheVolumeSharesAHost(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	v := &appliance.EtcdBackupStatus{Volume: &appliance.VolumeBackupStatus{Claim: "kubehenge-system/kubehenge-backups", SharesHost: true}}
	v.Where = v.Summary()
	if err := printBackups(cmd, v); err != nil || !strings.Contains(out.String(), appliance.SameHostWarning) {
		t.Errorf("status %v:\n%s", err, &out)
	}
}

func TestPrintRebootNodesCallsANodeThatDoesNotAnswerUnknown(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	var out testWriter
	cmd.SetOut(&out)
	silent := provisioner.RebootAnswer{Node: "pve3", Blocker: "It does not answer.", Unknown: true}
	if err := printRebootNodes(cmd, []provisioner.RebootAnswer{silent}, provisioner.RebootAnswer{Ready: true}); !errors.Is(err, errNotReadyForReboot) {
		t.Errorf("a node that does not answer: %v", err)
	}
	if want := "NODE  STATE    DETAIL\npve3  Unknown  It does not answer.\n"; string(out) != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
}

func TestPrintRebootNodesListsEachNodeAndFailsWhileOneWaits(t *testing.T) {
	t.Parallel()
	ready := provisioner.RebootAnswer{Node: "pve2", Ready: true}
	waits := provisioner.RebootAnswer{Node: "pve1", Blocker: "clusters/edge: stopping pve1 would leave 0 of 1 etcd members healthy"}
	cmd := &cobra.Command{}
	var out testWriter
	cmd.SetOut(&out)
	err := printRebootNodes(cmd, []provisioner.RebootAnswer{waits, ready}, provisioner.RebootAnswer{Ready: true})
	if !errors.Is(err, errNotReadyForReboot) || err.Error() != "not ready for a node reboot: pve1 must wait" {
		t.Errorf("a node that waits: %v", err)
	}
	want := "NODE  STATE  DETAIL\npve1  Wait   clusters/edge: stopping pve1 would leave 0 of 1 etcd members healthy\npve2  Ready  -\n"
	if string(out) != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
	if err = printRebootNodes(&cobra.Command{}, []provisioner.RebootAnswer{ready}, provisioner.RebootAnswer{Ready: true}); err != nil {
		t.Errorf("every node ready: %v", err)
	}
}
