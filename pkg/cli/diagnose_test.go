package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiagnoseWithAKubeconfigNeedsTheNamespace(t *testing.T) {
	t.Parallel()
	_, err := run(t, "diagnose", "web", "--kubeconfig", "none")
	if err == nil || !strings.Contains(err.Error(), "-n NAMESPACE") {
		t.Errorf("err = %v", err)
	}
}

func TestDiagnoseWritesTheInterfacesBundleAsTheLogin(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "PVEAPIToken=dev@pve!ci=secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/clusters/team-a/web/support-bundle":
			w.Header().Set("Content-Disposition", `attachment; filename="team-a-web.tar.gz"`)
			_, _ = w.Write([]byte("bundle"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	file := filepath.Join(dir, "web.tar.gz")

	cmd := newDiagnoseCommand()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"web", "-n", "team-a", "-f", file})
	if err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret")); err != nil || out.String() != file+"\n" {
		t.Fatalf("diagnose: %v\n%s", err, out.String())
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "bundle" { //nolint:gosec // the test's own file
		t.Errorf("the bundle holds %q: %v", got, err)
	}

	again := newDiagnoseCommand()
	again.SetOut(&out)
	again.SetErr(&out)
	again.SetArgs([]string{"web", "-n", "team-a", "-f", file})
	if err := again.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret")); err == nil || !strings.Contains(err.Error(), "--file") {
		t.Errorf("a second bundle to the same file: %v", err)
	}
}

func TestDiagnoseManagementWritesTheInterfacesManagementBundle(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/setup/management-bundle" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("management bundle"))
	}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "management.tar.gz")

	cmd := newDiagnoseCommand()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--management", "-f", file})
	if err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret")); err != nil || out.String() != file+"\n" {
		t.Fatalf("diagnose: %v\n%s", err, out.String())
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "management bundle" { //nolint:gosec // the test's own file
		t.Errorf("the bundle holds %q: %v", got, err)
	}
}
