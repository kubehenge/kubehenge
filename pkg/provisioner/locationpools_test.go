package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

type sharingPools struct {
	mu    sync.Mutex
	pools []string
}

func (s *sharingPools) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var data any
	switch r.Method {
	case http.MethodGet:
		found := []map[string]any{}
		if id := r.URL.Query().Get("poolid"); slices.Contains(s.pools, id) {
			found = append(found, map[string]any{"poolid": id, "members": []any{}})
		}
		data = found
	case http.MethodPost:
		body := map[string]string{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.pools = append(s.pools, body["poolid"])
	case http.MethodDelete:
		s.pools = slices.DeleteFunc(s.pools, func(p string) bool { return p == r.URL.Query().Get("poolid") })
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func (s *sharingPools) all() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.pools, " ")
}

func TestAClusterOnALocationHasEmptyPoolsOnTheFirstWhileItLives(t *testing.T) {
	t.Parallel()
	for workload, want := range map[string][2]string{
		"kubehenge":      {"kubehenge/berlin kubehenge/berlin/team-a.web", "kubehenge/berlin"},
		"home/kubehenge": {"home/kubehenge/berlin", "home/kubehenge/berlin"},
	} {
		t.Run(workload, func(t *testing.T) {
			t.Parallel()
			pools := &sharingPools{}
			srv := httptest.NewTLSServer(pools)
			t.Cleanup(srv.Close)
			c, err := pve.Connect(pve.Config{URL: srv.URL, Token: "root@pam!t=s", Insecure: true})
			if err != nil {
				t.Fatal(err)
			}
			first := &LocationPools{Proxmox: &Proxmox{Client: c}, WorkloadPool: workload}
			cloud := &fakeCloud{}
			r, _ := newReconciler(t, cloud)
			r.Pools, r.PoolsOf = first, "berlin"
			names := Names{Pool: workload + "/team-a.web"}
			r.ensureSharingPools(context.Background(), names)
			r.ensureSharingPools(context.Background(), names)
			if got := pools.all(); got != want[0] {
				t.Errorf("pools made: %q", got)
			}
			if _, err := r.removeCloud(context.Background(), names, Credentials{}, nil, false); err != nil {
				t.Fatal(err)
			}
			if got := pools.all(); got != want[1] {
				t.Errorf("pools left: %q", got)
			}
		})
	}
}
