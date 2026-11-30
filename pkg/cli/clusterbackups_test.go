package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// backupsAPI answers cluster web's backups route.
func backupsAPI(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/clusters/clusters/web":
		_, _ = io.WriteString(w, `{"namespace":"clusters","name":"web"}`)
	case "GET /api/clusters/clusters/web/backups":
		_, _ = io.WriteString(w, `{"enabled":true,"backups":[
			{"name":"web-daily-20261102","phase":"Completed","scheduled":true,"started":"2026-11-02T02:00:00Z","expires":"2026-12-02T02:00:00Z"},
			{"name":"kubehenge-x7k2p","phase":"InProgress","scheduled":false,"started":"2026-11-02T08:00:00Z"}]}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// The CLI lists a cluster's backups as a table, or as the interface's whole answer, so that
// restore can name one.
func TestClusterBackupsList(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(backupsAPI))
	t.Cleanup(srv.Close)
	const token = "dev@pve!ci=secret" //nolint:gosec // the fake interface's own

	out, err := runCluster(t, srv.URL, token, "backups", "list", "web", "-n", "clusters")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NAME", "web-daily-20261102", "Completed", "schedule", "kubehenge-x7k2p", "request"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	out, err = runCluster(t, srv.URL, token, "backups", "list", "web", "-n", "clusters", "-o", "json")
	if err != nil || !strings.Contains(out, `"name": "kubehenge-x7k2p"`) {
		t.Errorf("json: %q, %v", out, err)
	}
	out, err = runCluster(t, srv.URL, token, "backups", "list", "web", "-n", "clusters", "-o", "yaml")
	if err != nil || !strings.Contains(out, "name: kubehenge-x7k2p") {
		t.Errorf("yaml: %q, %v", out, err)
	}
	if _, err = runCluster(t, srv.URL, token, "backups", "list", "web", "-n", "clusters", "-o", "xml"); err == nil {
		t.Error("accepted -o xml")
	}
}
