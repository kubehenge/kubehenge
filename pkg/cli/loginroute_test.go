package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const loginToken = "dev@pve!ci=secret" //nolint:gosec // the fake interface's own

// loginRecorder stands in for the interface and records each request as "METHOD path auth".
type loginRecorder struct {
	mu    sync.Mutex
	seen  []string
	bodys map[string]string
	list  []map[string]any
	job   *appliance.JobView
	// down and unread are the templates the list leaves out.
	down, unread []map[string]any
	// running has a started build stay running, and failLists fails that many reads of the list after it.
	running   bool
	failLists int
}

func (f *loginRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.seen = append(f.seen, key+" "+r.Header.Get("Authorization"))
	if f.bodys == nil {
		f.bodys = map[string]string{}
	}
	f.bodys[key] = string(raw)
	f.mu.Unlock()
	switch key {
	case "GET /api/templates":
		f.mu.Lock()
		failed := f.running && f.failLists > 0 && f.bodys["POST /api/templates"] != ""
		if failed {
			f.failLists--
		}
		f.mu.Unlock()
		if failed {
			http.Error(w, `{"error":"bad gateway"}`, http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"templates": f.list, "down": f.down, "unread": f.unread, "job": f.job}) //nolint:errchkjson // the test's own values
	case "DELETE /api/templates/101", "DELETE /api/release-pins/v1.36.6+rke2r1":
		w.WriteHeader(http.StatusNoContent)
	case "POST /api/templates/101/rollout":
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"clusters":["default/one","default/two"]}`)
	case "POST /api/templates/refresh":
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{}`)
	case "POST /api/templates":
		w.WriteHeader(http.StatusAccepted)
		state := appliance.StateSucceeded
		if f.running {
			state = appliance.StateRunning
		}
		_ = json.NewEncoder(w).Encode(appliance.JobView{State: state, Log: []string{"Building"}}) //nolint:errchkjson // the test's own values
	case "POST /api/release-pins/check":
		_, _ = io.WriteString(w, `{"version":"v1.36.6+rke2r1","file":"aaa","script":"bbb"}`)
	case "POST /api/release-pins":
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	default:
		http.Error(w, `{"error":"unexpected `+key+`"}`, http.StatusNotFound)
	}
}

func (f *loginRecorder) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

// newLoginRecorder serves one built rke2 template, VM 101, and is signed in to by a token login.
func newLoginRecorder(t *testing.T) (*loginRecorder, string, string) {
	t.Helper()
	line, err := templates.Plan(&templates.Request{Distribution: templates.RKE2})
	if err != nil {
		t.Fatal(err)
	}
	made := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	built, err := line.Build(made)
	if err != nil {
		t.Fatal(err)
	}
	f := &loginRecorder{list: []map[string]any{{
		"vmid": 101, "node": "pve1", "name": built.Name, "tags": built.Tags, "build": templates.BuildTag(made),
		"hardware": map[string]any{"cpuType": "host", "ssd": true, "ioThread": true},
	}}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL, templates.BuildTag(made)
}

// runSignedIn runs a command with the login of a token at url, or with no login for an empty token.
func runSignedIn(t *testing.T, url string, args ...string) (string, error) {
	t.Helper()
	root := NewRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := Execute(loggedIn(t, url, loginToken), root)
	return out.String(), err
}

func wantRequests(t *testing.T, f *loginRecorder, want ...string) {
	t.Helper()
	got := f.requests()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

const auth = " PVEAPIToken=" + loginToken

func TestTemplateCommandsGoThroughTheLogin(t *testing.T) {
	t.Parallel()
	f, url, build := newLoginRecorder(t)

	out, err := runSignedIn(t, url, "template", "list")
	if err != nil || !strings.Contains(out, "101 pve1 kubehenge-rke2-") || !strings.Contains(out, "host,ssd,iothread") {
		t.Errorf("list = %q, %v", out, err)
	}
	if out, err = runSignedIn(t, url, "template", "rollout", "rke2", "--build", build); err != nil || !strings.Contains(out, "rolling out "+build+" to default/one, default/two") {
		t.Errorf("rollout = %q, %v", out, err)
	}
	if out, err = runSignedIn(t, url, "template", "delete", "rke2", "--build", build); err != nil || !strings.Contains(out, "deleted 101 ") {
		t.Errorf("delete = %q, %v", out, err)
	}
	if out, err = runSignedIn(t, url, "template", "refresh"); err != nil || !strings.Contains(out, "refresh asked for") {
		t.Errorf("refresh = %q, %v", out, err)
	}
	wantRequests(t, f,
		"GET /api/templates"+auth,
		"GET /api/templates"+auth, "POST /api/templates/101/rollout"+auth,
		"GET /api/templates"+auth, "DELETE /api/templates/101"+auth,
		"POST /api/templates/refresh"+auth)
}

func TestTemplateListSaysWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	f, url, _ := newLoginRecorder(t)
	list := func() (string, string) {
		t.Helper()
		root := NewRoot()
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)
		root.SetArgs([]string{"template", "list"})
		if err := Execute(loggedIn(t, url, loginToken), root); err != nil {
			t.Fatal(err)
		}
		return out.String(), errOut.String()
	}
	listed, said := list()
	if !strings.HasPrefix(listed, "101 pve1 ") || said != "" {
		t.Errorf("list = %q, said %q", listed, said)
	}
	f.down = []map[string]any{{"vmid": 102, "node": "pve2"}}
	f.unread = []map[string]any{{"vmid": 103, "node": "pve1", "name": "kubehenge-talos"}}
	out, said := list()
	want := "Template VM 102 is on node pve2, which is down.\nTemplate kubehenge-talos on node pve1 is unread.\n"
	if out != listed || said != want {
		t.Errorf("list = %q, said %q, want %q", out, said, want)
	}
}

func TestTemplateCreateGoesThroughTheLoginAndFollowsTheBuild(t *testing.T) {
	t.Parallel()
	f, url, _ := newLoginRecorder(t)
	out, err := runSignedIn(t, url, "template", "create", "rke2", "--node", "pve1", "--storage", "shared", "--new-build")
	if err != nil || !strings.Contains(out, "Building") || !strings.Contains(out, "101 kubehenge-rke2-") {
		t.Errorf("create = %q, %v", out, err)
	}
	var body map[string]any
	if err = json.Unmarshal([]byte(f.bodys["POST /api/templates"]), &body); err != nil {
		t.Fatal(err)
	}
	if body["distribution"] != "rke2" || body["node"] != "pve1" || body["storage"] != "shared" || body["nodeOS"] != templates.DefaultNodeOS.String() || body["importStorage"] != "local" {
		t.Errorf("the request was %v", body)
	}
	if _, ok := body["bridge"]; ok {
		t.Errorf("an offline build was sent a bridge: %v", body)
	}
	wantRequests(t, f, "GET /api/templates"+auth, "GET /api/proxmox/storages"+auth, "POST /api/templates"+auth, "GET /api/templates"+auth)
}

func TestTemplateCreateAsksAgainAfterAFailedPoll(t *testing.T) {
	t.Parallel()
	f, url, _ := newLoginRecorder(t)
	f.running, f.failLists = true, 2
	f.job = nil
	out, err := runSignedIn(t, url, "template", "create", "rke2", "--node", "pve1", "--storage", "shared", "--new-build")
	if err != nil || !strings.Contains(out, "101 kubehenge-rke2-") {
		t.Errorf("create = %q, %v", out, err)
	}
}

func TestTemplateCreateSaysTheBuildGoesOn(t *testing.T) {
	t.Parallel()
	f, url, _ := newLoginRecorder(t)
	f.running, f.failLists = true, 100
	_, err := runSignedIn(t, url, "template", "create", "rke2", "--node", "pve1", "--storage", "shared", "--new-build")
	if err == nil || !strings.Contains(err.Error(), "goes on in the interface") {
		t.Errorf("create = %v, want it to say the build goes on", err)
	}
}

func TestReleaseCommandsGoThroughTheLogin(t *testing.T) {
	t.Parallel()
	f, url, _ := newLoginRecorder(t)
	out, err := runSignedIn(t, url, "release", "pin", "v1.36.6+rke2r1", "--yes")
	if err != nil || !strings.Contains(out, "pinned v1.36.6+rke2r1") || !strings.Contains(out, "aaa") {
		t.Errorf("pin = %q, %v", out, err)
	}
	if out, err = runSignedIn(t, url, "release", "unpin", "v1.36.6+rke2r1"); err != nil || !strings.Contains(out, "unpinned v1.36.6+rke2r1") {
		t.Errorf("unpin = %q, %v", out, err)
	}
	wantRequests(t, f, "POST /api/release-pins/check"+auth, "POST /api/release-pins"+auth, "DELETE /api/release-pins/v1.36.6+rke2r1"+auth)
	if got := f.bodys["POST /api/release-pins"]; !strings.Contains(got, `"file":"aaa"`) || !strings.Contains(got, `"script":"bbb"`) {
		t.Errorf("the pin saved was %s", got)
	}
}

// Without a login the commands keep their direct way, and the error names the login first.
func TestTemplateAndReleaseCommandsWithoutALoginNameIt(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("KUBEHENGE_PROXMOX_TOKEN", "")
	for _, args := range [][]string{{"template", "list"}, {"release", "unpin", "v1.36.6+rke2r1"}} {
		root := NewRoot()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs(args)
		err := Execute(loggedIn(t, "", ""), root)
		if err == nil || !strings.HasPrefix(err.Error(), "Not signed in") || !strings.Contains(err.Error(), "kubehenge login") {
			t.Errorf("%v gave %v, want an error naming kubehenge login", args, err)
		}
	}
}

// A flag that has the interface no counterpart sends a signed-in command the direct way. When that
// way has no token, the error says so and does not send the user to sign in again.
func TestADirectFlagWhileSignedInIsNamedWhenTheDirectWayHasNoToken(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("KUBEHENGE_PROXMOX_TOKEN", "")
	_, url, _ := newLoginRecorder(t)
	for args, flag := range map[string]string{"template list --pool other": "--pool", "release unpin v1.36.6+rke2r1 --namespace other": "--namespace"} {
		_, err := runSignedIn(t, url, strings.Fields(args)...)
		if err == nil || !strings.HasPrefix(err.Error(), flag+" needs a ") || strings.Contains(err.Error(), "run kubehenge login") {
			t.Errorf("%s gave %v", args, err)
		}
	}
}
