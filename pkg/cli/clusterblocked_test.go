package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// blockedAPI answers a cluster the interface says cannot be changed now, and records every write.
type blockedAPI struct {
	mu     sync.Mutex
	writes []string
}

func (b *blockedAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/clusters":
		_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
	case "GET /api/clusters/clusters/web":
		_, _ = io.WriteString(w, `{"namespace":"clusters","name":"web","version":"v1.34.1","blocked":{"upgrade":{"why":"Template build under way","link":"/runs/template"},"scale":{"why":"Template build under way","link":"/runs/template"},"delete":{"why":"Being deleted"},"backUp":{"why":"Backups off"},"etcdSnapshot":{"why":"Being deleted"}}}`)
	default:
		b.mu.Lock()
		b.writes = append(b.writes, r.Method+" "+r.URL.Path)
		b.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

// An action the interface shows off is refused with its reason before the CLI asks or sends anything.
func TestClusterActionsRefuseWhatTheInterfaceShowsOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"upgrade", "web", "--version", "v1.35.1"}, "cannot upgrade now: template build under way"},
		{[]string{"scale", "web", "--control-planes", "3"}, "cannot scale now: template build under way"},
		{[]string{"delete", "web", "--yes"}, "cannot delete now: being deleted"},
		{[]string{"backup", "web"}, "cannot back up now: backups off"},
		{[]string{"etcd-snapshots", "take", "web"}, "cannot take a snapshot now: being deleted"},
	} {
		api := &blockedAPI{}
		srv := httptest.NewServer(api)
		t.Cleanup(srv.Close)
		_, err := runCluster(t, srv.URL, "dev@pve!ci=secret", tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
		api.mu.Lock()
		if len(api.writes) != 0 {
			t.Errorf("%v: sent %v", tc.args, api.writes)
		}
		api.mu.Unlock()
	}
}
