package templates

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/luthermonson/go-proxmox"
)

// poolAPI is a Proxmox VE with the pools in existing, which refuses creating one when refuseCreate is set.
type poolAPI struct {
	mu           sync.Mutex
	existing     []string
	refuseCreate bool
	created      []string
}

func (p *poolAPI) client(t *testing.T) *proxmox.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.URL.Path != "/api2/json/pools" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			if p.refuseCreate {
				http.Error(w, "Permission check failed (/pool, Pool.Allocate)", http.StatusForbidden)
				return
			}
			var body struct {
				PoolID string `json:"poolid"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			p.created = append(p.created, body.PoolID)
		}
		list := []map[string]any{}
		for _, id := range p.existing {
			list = append(list, map[string]any{"poolid": id})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": list}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return proxmox.NewClient(srv.URL + "/api2/json")
}

func TestEnsurePoolCreatesAMissingPoolOnce(t *testing.T) {
	t.Parallel()
	p := &poolAPI{existing: []string{"other"}}
	if err := EnsurePool(t.Context(), p.client(t), testPool); err != nil {
		t.Fatal(err)
	}
	if len(p.created) != 1 || p.created[0] != testPool {
		t.Errorf("created %v, want %s once", p.created, testPool)
	}
}

func TestEnsurePoolNamesThePoolAndTheRightWhenCreatingIsRefused(t *testing.T) {
	t.Parallel()
	p := &poolAPI{refuseCreate: true}
	err := EnsurePool(t.Context(), p.client(t), testPool)
	if err == nil || !strings.Contains(err.Error(), "pool "+testPool+" is missing") || !strings.Contains(err.Error(), "Pool.Allocate") {
		t.Errorf("EnsurePool() = %v, want the pool and Pool.Allocate named", err)
	}
}

func TestEnsurePoolLeavesAPoolThatExists(t *testing.T) {
	t.Parallel()
	p := &poolAPI{existing: []string{testPool}}
	if err := EnsurePool(t.Context(), p.client(t), testPool); err != nil {
		t.Fatal(err)
	}
	if len(p.created) != 0 {
		t.Errorf("created %v, want none", p.created)
	}
}
