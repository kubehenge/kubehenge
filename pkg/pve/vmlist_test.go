package pve

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"
)

// vmListServer answers the resource list with the VMIDs it holds now and counts the requests.
type vmListServer struct {
	mu      sync.Mutex
	vmids   []int
	asked   atomic.Int32
	release chan struct{}
}

func (s *vmListServer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.asked.Add(1)
	if s.release != nil {
		<-s.release
	}
	s.mu.Lock()
	list := make([]map[string]int, 0, len(s.vmids))
	for _, id := range s.vmids {
		list = append(list, map[string]int{"vmid": id})
	}
	s.mu.Unlock()
	if err := json.NewEncoder(w).Encode(map[string]any{"data": list}); err != nil {
		panic(err)
	}
}

func vmListClient(t *testing.T, s *vmListServer) *proxmox.Client {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return proxmox.NewClient(srv.URL + "/api2/json")
}

func TestConcurrentVMListsMakeOneRequest(t *testing.T) {
	t.Parallel()
	s := &vmListServer{vmids: []int{101, 102}, release: make(chan struct{})}
	c := vmListClient(t, s)
	var wg sync.WaitGroup
	got := make([][]struct {
		VMID int `json:"vmid"`
	}, 2)
	errs := make([]error, 2)
	for i := range got {
		wg.Go(func() { errs[i] = ListVMs(context.Background(), c, &got[i]) })
	}
	for s.asked.Load() == 0 {
		time.Sleep(time.Millisecond) // until the first read is in flight, held by the server
	}
	close(s.release)
	wg.Wait()
	for i := range got {
		if errs[i] != nil || len(got[i]) != 2 {
			t.Errorf("caller %d got %v, %v", i, got[i], errs[i])
		}
	}
	if n := s.asked.Load(); n != 1 {
		t.Errorf("%d requests for two concurrent lists, want 1", n)
	}
}

func TestVMListUncachedReadsFresh(t *testing.T) {
	t.Parallel()
	s := &vmListServer{vmids: []int{101}}
	c := vmListClient(t, s)
	var list []struct {
		VMID int `json:"vmid"`
	}
	if err := ListVMs(context.Background(), c, &list); err != nil || len(list) != 1 {
		t.Fatalf("first list %v, %v", list, err)
	}
	s.mu.Lock()
	s.vmids = nil
	s.mu.Unlock()
	if err := ListVMs(context.Background(), c, &list); err != nil || len(list) != 1 {
		t.Errorf("a second list within the TTL gave %v, %v, want the kept answer", list, err)
	}
	if err := ListVMsUncached(context.Background(), c, &list); err != nil || len(list) != 0 {
		t.Errorf("the uncached list gave %v, %v, want the VM gone", list, err)
	}
}
