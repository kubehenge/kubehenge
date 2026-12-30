package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// poolAPI answers a cluster that runs v1.37.1 with the default pool and one of its own, and keeps
// what it is sent.
type poolAPI struct {
	mu   sync.Mutex
	sent []string
}

func (p *poolAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch r.Method + " " + r.URL.Path {
	case "GET /api/clusters":
		_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
	case "POST /api/clusters/proposal":
		p.record(r.Method + " " + r.URL.Path + " " + string(body))
		if strings.Contains(string(body), `"storage"`) || !strings.Contains(string(body), "asks") {
			_, _ = io.WriteString(w, `{"cluster":{"name":"web"},"choices":[{"field":"storage","value":"b","reason":"given"}],"questions":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"cluster":{},"choices":[],"questions":[{"field":"storage","question":"choose a storage","answers":["a","b"]}]}`)
	case "GET /api/classes":
		_, _ = io.WriteString(w, `[{"name":"talos"}]`)
	case "GET /api/clusters/clusters/web":
		_, _ = io.WriteString(w, `{"version":"v1.37.1","workerPools":[{"name":"md-0","label":"Workers"},{"name":"gpu","label":"gpu"}]}`)
	case "GET /api/clusters/clusters/web/upgrade-checks":
		p.record("checked")
		_, _ = io.WriteString(w, `{"lines":["a removed API"]}`)
	default:
		p.record(r.Method + " " + r.URL.Path + " " + string(body))
		_, _ = io.WriteString(w, `{}`)
	}
}

func (p *poolAPI) record(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, s)
}

func (p *poolAPI) all() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.sent, "\n")
}

func TestClusterCreateBuildsTheWizardsRequestFromFlags(t *testing.T) {
	t.Parallel()
	api := &poolAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	out, err := runCluster(t, srv.URL, "dev@pve!ci=secret", "create", "web", "--class", "talos", "--version", "v1.37.1", "--workers", "2")
	if err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	want := `POST /api/clusters/proposal {"distribution":"talos","name":"web","version":"v1.37.1","workerReplicas":2}` + "\n" +
		`POST /api/clusters {"name":"web"}`
	if got := api.all(); got != want {
		t.Errorf("sent %q, want %q", got, want)
	}
	if !strings.HasPrefix(out, "storage: b (given)\n") {
		t.Errorf("printed %q", out)
	}
	_, err = runCluster(t, srv.URL, "dev@pve!ci=secret", "create", "asks", "--class", "talos")
	if err == nil || !strings.Contains(err.Error(), "--storage: choose a storage (a, b)") || strings.HasSuffix(api.all(), `POST /api/clusters {"name":"web"}`) {
		t.Errorf("an open question: %v, sent %q", err, api.all())
	}
	if _, err = runCluster(t, srv.URL, "dev@pve!ci=secret", "create", "asks", "--class", "talos", "--storage", "b"); err != nil {
		t.Errorf("the answered question: %v", err)
	}
	if _, err = runCluster(t, srv.URL, "dev@pve!ci=secret", "create", "-f", "x.yaml", "--storage", "b"); err == nil {
		t.Error("--storage with a file was accepted")
	}
	if _, err = runCluster(t, srv.URL, "dev@pve!ci=secret", "create", "web", "-f", "x.yaml"); err == nil {
		t.Error("a name with a file was accepted")
	}
}

func TestClusterBackupAndRestoreUseTheInterfacesCalls(t *testing.T) {
	t.Parallel()
	api := &poolAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	const token = "dev@pve!ci=secret" //nolint:gosec // the fake interface's own
	if _, err := runCluster(t, srv.URL, token, "backup", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCluster(t, srv.URL, token, "restore", "web", "--backup", "b1", "--namespaces", "shop", "--without-volumes"); err != nil {
		t.Fatal(err)
	}
	got := api.all()
	for _, want := range []string{
		"POST /api/clusters/clusters/web/backups ",
		`POST /api/clusters/clusters/web/restores {"backup":"b1","namespaces":["shop"],"volumeData":false}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sent %q, want it to hold %q", got, want)
		}
	}
	if _, err := runCluster(t, srv.URL, token, "restore", "web"); err == nil {
		t.Error("a restore without a backup was accepted")
	}
}

func TestClusterListGivesTheFleetsReason(t *testing.T) {
	t.Parallel()
	items := []fleetItem{{Section: "pods", What: "a pod"}, {Section: "health", What: "etcd disk slow"}, {Section: "health", What: "x"}}
	for _, tc := range []struct {
		verdict string
		items   []fleetItem
		more    int
		want    string
	}{
		{"degraded", items, 1, "etcd disk slow and 2 more"},
		{"degraded", items[:2], 0, "etcd disk slow"},
		{"unreachable", nil, 0, "API server unreachable"},
		{"healthy", items[:1], 0, ""},
	} {
		if got := fleetReason(tc.verdict, tc.items, tc.more); got != tc.want {
			t.Errorf("reason = %q, want %q", got, tc.want)
		}
	}
}

func TestClusterPoolsTakeTheNameTheInterfaceShows(t *testing.T) {
	t.Parallel()
	api := &poolAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	const token = "dev@pve!ci=secret" //nolint:gosec // the fake interface's own

	for _, args := range [][]string{
		{"scale", "web", "--workers", "Workers=5", "--workers", "gpu=1"},
		{"pool", "set", "web", "workers", "--label", "a=b"},
		{"pool", "delete", "web", "workers", "--yes"},
	} {
		if _, err := runCluster(t, srv.URL, token, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	got := api.all()
	for _, want := range []string{
		`PATCH /api/clusters/clusters/web {"workerPools":{"gpu":1,"md-0":5}}`,
		`PATCH /api/clusters/clusters/web {"pools":{"md-0":{`,
		`PATCH /api/clusters/clusters/web {"pools":{"md-0":null}}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sent\n%s\nwant %s", got, want)
		}
	}
}

func TestClusterPoolDeleteAsksForYes(t *testing.T) {
	t.Parallel()
	api := &poolAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)

	_, err := runCluster(t, srv.URL, "dev@pve!ci=secret", "pool", "delete", "web", "md-0")
	if err == nil || !strings.Contains(err.Error(), "add --yes") || api.all() != "" {
		t.Errorf("delete without --yes = %v, sent %q", err, api.all())
	}
}

func TestClusterUpgradeRefusesAJumpBeforeAsking(t *testing.T) {
	t.Parallel()
	api := &poolAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)

	_, err := runCluster(t, srv.URL, "dev@pve!ci=secret", "upgrade", "web", "--version", "v1.39.0")
	if err == nil || !strings.Contains(err.Error(), "one minor version at most") || api.all() != "" {
		t.Errorf("upgrade two minors on = %v, sent %q", err, api.all())
	}
}

func TestConfirmedEndsThePromptsLineWithoutATerminal(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	if confirmed(strings.NewReader(""), &out) || !strings.HasSuffix(out.String(), "[y/N] \n") {
		t.Errorf("prompt = %q", out.String())
	}
}

func TestSignedInAsNamesTheUser(t *testing.T) {
	t.Parallel()
	if got := signedInAs("root@pam", ""); got != " as root@pam" {
		t.Errorf("user = %q", got)
	}
	if got := signedInAs("", "dev@pve!ci=secret"); got != " as dev@pve!ci" {
		t.Errorf("token = %q", got)
	}
}

func TestAnUnknownFlagPointsToTheHelp(t *testing.T) {
	t.Parallel()
	root := NewRoot()
	root.SetArgs([]string{"cluster", "list", "--wide"})
	root.SetErr(io.Discard)
	root.SetOut(io.Discard)
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), `see "kubehenge cluster list --help"`) {
		t.Errorf("error = %v", err)
	}
}
