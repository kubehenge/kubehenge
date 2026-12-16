package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// generationAPI answers the cluster "web" at generation 7 and records the generation header of each
// change. It answers a change with status, 202 where that is 0.
type generationAPI struct {
	mu     sync.Mutex
	sent   []string
	status int
}

func (f *generationAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/clusters":
		_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
	case r.Method == http.MethodGet:
		_, _ = io.WriteString(w, `{"generation":7,"workerPools":[{"name":"md-0"}],"variables":{"headlamp":{"enabled":false},"backups":{"enabled":true}}}`)
	case strings.HasSuffix(r.URL.Path, "/plan"):
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodPatch:
		f.mu.Lock()
		f.sent = append(f.sent, r.Header.Get(generationHeader))
		f.mu.Unlock()
		if f.status != 0 {
			w.WriteHeader(f.status)
			_, _ = io.WriteString(w, `{"error":"the cluster changed meanwhile. Reload and try again"}`)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{}`)
	}
}

func TestClusterChangesBuiltFromAReadSendItsGeneration(t *testing.T) {
	t.Parallel()
	const token = "dev@pve!ci=secret" //nolint:gosec // the fake interface's own
	for _, args := range [][]string{
		{"addon", "enable", "web", "headlamp"},
		{"backup-schedule", "web", "--schedule", "0 3 * * *"},
		{"pool", "set", "web", "md-0", "--cores", "4"},
	} {
		api := &generationAPI{}
		srv := httptest.NewServer(api)
		t.Cleanup(srv.Close)
		if _, err := runCluster(t, srv.URL, token, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if len(api.sent) != 1 || api.sent[0] != "7" {
			t.Errorf("%v sent the generation %q, want one change with 7", args, api.sent)
		}
	}
}

func TestClusterChangeOfAChangedClusterSaysToRunItAgain(t *testing.T) {
	t.Parallel()
	api := &generationAPI{status: http.StatusPreconditionFailed}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	_, err := runCluster(t, srv.URL, "dev@pve!ci=secret", "addon", "enable", "web", "headlamp")
	if err == nil || err.Error() != "the cluster changed meanwhile: run the command again" {
		t.Errorf("error = %v, want the plain line", err)
	}
}
