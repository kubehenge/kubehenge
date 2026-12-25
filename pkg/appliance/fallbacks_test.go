package appliance

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// clusterOf is a Proxmox VE node that answers /cluster/status with the nodes, and an appliance set
// up against it.
func clusterOf(t *testing.T, status func() (int, []map[string]any)) (*Appliance, *pve.Ticket) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/cluster/status") {
			http.NotFound(w, r)
			return
		}
		code, nodes := status()
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(map[string]any{"data": nodes}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Appliance{Dir: t.TempDir(), ProxmoxURL: srv.URL, ProxmoxCAFile: ca, Log: slog.New(slog.DiscardHandler)}
	t.Cleanup(func() { _ = pve.SetFallbacks(srv.URL, nil) })
	return a, &pve.Ticket{Token: "kubehenge@pve!appliance=s3cret"} //nolint:gosec // test data
}

func nodeEntry(name, address string, local int) map[string]any {
	return map[string]any{"type": "node", "name": name, "ip": address, "local": local}
}

// liveNode is another node's API, whose address is host:port.
func liveNode(t *testing.T) (string, string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "https://"), srv.URL
}

// deadNode is the address of a node that gives no connection.
func deadNode(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	return l.Addr().String()
}

func saved(t *testing.T, a *Appliance) map[string]string {
	t.Helper()
	got, ok := a.savedFallbacks()
	if !ok {
		t.Fatal("the saved fallbacks do not parse")
	}
	return got
}

func save(t *testing.T, a *Appliance, byNode map[string]string) {
	t.Helper()
	if err := a.saveFallbacks(byNode); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshSavesTheNodesThatAnswerAndKeepsTheOnesThatGiveNoConnection(t *testing.T) {
	t.Parallel()
	bAddress, bURL := liveNode(t)
	down := deadNode(t)
	a, ticket := clusterOf(t, func() (int, []map[string]any) {
		return http.StatusOK, []map[string]any{nodeEntry("a", "127.0.0.9", 1), nodeEntry("b", bAddress, 0), nodeEntry("c", down, 0)}
	})
	save(t, a, map[string]string{"c": "https://" + down})
	a.refreshFallbacks(t.Context(), ticket)
	want := map[string]string{"b": bURL, "c": "https://" + down}
	if got := saved(t, a); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("saved %v, want %v", got, want)
	}
	if got := a.FallbackURLs(); !slices.Equal(got, []string{bURL, "https://" + down}) {
		t.Errorf("URLs %v, in node order", got)
	}
}

func TestApplyGivesTheModuleTheSavedFallbacks(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	save(t, a, map[string]string{"pve2": "https://192.0.2.2:8006"})
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		t.Fatal(err)
	}
	if err := a.writeConfig(settings("pve1"), VMIDRange{}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(a.workdir(), "terraform.tfvars.json"))
	if err != nil {
		t.Fatal(err)
	}
	type moduleSettings struct {
		Fallbacks []string `json:"proxmoxFallbackEndpoints"`
	}
	var vars map[string]json.RawMessage
	if err := json.Unmarshal(raw, &vars); err != nil {
		t.Fatal(err)
	}
	var got moduleSettings
	if err := json.Unmarshal(vars["settings"], &got); err != nil || !slices.Equal(got.Fallbacks, []string{"https://192.0.2.2:8006"}) {
		t.Errorf("the module gets the fallbacks %v, %v", got.Fallbacks, err)
	}
}

func TestRefreshDropsANodeThatLeftTheCluster(t *testing.T) {
	t.Parallel()
	bAddress, bURL := liveNode(t)
	a, ticket := clusterOf(t, func() (int, []map[string]any) {
		return http.StatusOK, []map[string]any{nodeEntry("a", "127.0.0.9", 1), nodeEntry("b", bAddress, 0)}
	})
	save(t, a, map[string]string{"b": bURL, "c": "https://192.0.2.3:8006"})
	a.refreshFallbacks(t.Context(), ticket)
	if got := saved(t, a); len(got) != 1 || got["b"] != bURL {
		t.Errorf("saved %v", got)
	}
}

func TestRefreshKeepsTheFallbackThatAnswersForADeadPrimary(t *testing.T) {
	t.Parallel()
	a, ticket := clusterOf(t, func() (int, []map[string]any) {
		return http.StatusOK, []map[string]any{nodeEntry("b", "127.0.0.1", 1)}
	})
	up := a.ProxmoxURL
	a.ProxmoxURL = "https://" + deadNode(t)
	save(t, a, map[string]string{"b": up})
	t.Cleanup(func() {
		if err := pve.SetFallbacks(a.ProxmoxURL, nil); err != nil {
			t.Error(err)
		}
	})
	if err := a.UseFallbacks(); err != nil {
		t.Fatal(err)
	}
	a.refreshFallbacks(t.Context(), ticket)
	if got := saved(t, a); got["b"] != up {
		t.Errorf("saved %v", got)
	}
	if got := pve.Fallback(a.ProxmoxURL); got != up {
		t.Errorf("the fallback in use is %q, want %q", got, up)
	}
}

func TestRefreshLeavesTheFileAloneWhereProxmoxVERefusesTheList(t *testing.T) {
	t.Parallel()
	a, ticket := clusterOf(t, func() (int, []map[string]any) { return http.StatusForbidden, nil })
	save(t, a, map[string]string{"b": "https://192.0.2.2:8006"})
	path := filepath.Join(a.Dir, fallbacksFile)
	before, err := os.ReadFile(path) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	a.refreshFallbacks(t.Context(), ticket)
	after, err := os.ReadFile(path) //nolint:gosec // the test's own file
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("file changed: %q, %v", after, err)
	}
}

func TestRefreshOnOneNodeWritesNoFile(t *testing.T) {
	t.Parallel()
	a, ticket := clusterOf(t, func() (int, []map[string]any) {
		return http.StatusOK, []map[string]any{nodeEntry("a", "127.0.0.9", 1)}
	})
	a.refreshFallbacks(t.Context(), ticket)
	if _, err := os.Stat(filepath.Join(a.Dir, fallbacksFile)); !os.IsNotExist(err) {
		t.Errorf("a file for no fallbacks: %v", err)
	}
}

func TestSavedFallbacksReachTheClientsAndAFileThatDoesNotParseIsRewritten(t *testing.T) {
	t.Parallel()
	_, fallbackURL := liveNode(t)
	a, ticket := clusterOf(t, func() (int, []map[string]any) { return http.StatusOK, nil })
	// The node the appliance is set up with is down: nothing listens at its address.
	cluster := a.ProxmoxURL
	a.ProxmoxURL = "https://" + deadNode(t)
	save(t, a, map[string]string{"b": fallbackURL})
	if err := a.UseFallbacks(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pve.SetFallbacks(a.ProxmoxURL, nil) })
	c, err := pve.Connect(pve.Config{URL: a.ProxmoxURL, Token: ticket.Token, CAFile: a.ProxmoxCAFile})
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	// The fallback is a test server that answers 404, which is an answer: the call failed over.
	if err = c.Get(t.Context(), "/version", &v); err == nil || strings.Contains(err.Error(), "refused") {
		t.Errorf("got %v, want the fallback's answer", err)
	}
	if err = os.WriteFile(filepath.Join(a.Dir, fallbacksFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = a.UseFallbacks(); err != nil || len(a.FallbackURLs()) != 0 {
		t.Fatalf("a file that does not parse: %v, %v", err, a.FallbackURLs())
	}
	a.ProxmoxURL = cluster
	a.refreshFallbacks(t.Context(), ticket)
	if _, err = os.Stat(filepath.Join(a.Dir, fallbacksFile)); !os.IsNotExist(err) {
		t.Errorf("the file was not rewritten: %v", err)
	}
}
