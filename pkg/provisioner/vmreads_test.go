package provisioner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// mtuPVE serves two VMs of pool p on two nodes and counts each VM's configuration reads.
type mtuPVE struct {
	mu      sync.Mutex
	configs map[string]int
}

func (f *mtuPVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	var data any
	switch {
	case path == "/cluster/resources":
		data = []map[string]any{
			{"vmid": 101, "node": "pve1", "pool": "p", "type": "qemu", "template": 0},
			{"vmid": 102, "node": "pve2", "pool": "p", "type": "qemu", "template": 0},
		}
	case strings.HasSuffix(path, "/config"):
		f.mu.Lock()
		f.configs[path]++
		f.mu.Unlock()
		data = map[string]string{"net0": "virtio=AA:BB,bridge=vmbr0,mtu=1400"}
	default:
		http.Error(w, `{"message":"unexpected `+path+`"}`, http.StatusNotFound)
		return
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		panic(err)
	}
}

func TestNodeMTUsReadEachVMsConfigurationOnceAcrossRounds(t *testing.T) {
	t.Parallel()
	f := &mtuPVE{configs: map[string]int{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	now := time.Unix(1_000, 0)
	p := &Proxmox{Client: proxmox.NewClient(srv.URL + "/api2/json"), Now: func() time.Time { return now }}
	online := []Node{{Name: "pve1", Major: 9}, {Name: "pve2", Major: 9}}
	for round := range 2 {
		got, err := p.NodeMTUs(t.Context(), "p", online)
		if err != nil || got["pve1"] != 1400 || got["pve2"] != 1400 {
			t.Fatalf("round %d: %v, %v", round, got, err)
		}
		now = now.Add(15 * time.Second)
	}
	for path, n := range f.configs {
		if n != 1 {
			t.Errorf("%s read %d times across two rounds, want 1", path, n)
		}
	}
	if len(f.configs) != 2 {
		t.Errorf("%d configurations read, want 2", len(f.configs))
	}
	now = now.Add(vmMTUFresh)
	if _, err := p.NodeMTUs(t.Context(), "p", online); err != nil {
		t.Fatal(err)
	}
	for path, n := range f.configs {
		if n != 2 {
			t.Errorf("%s read %d times after the bound, want 2", path, n)
		}
	}
}

func TestKeptMTUIsForTheNodeItWasReadOn(t *testing.T) {
	t.Parallel()
	p := &Proxmox{}
	p.keepMTU(101, "pve1", 1400, time.Unix(1_000, 0))
	if mtu, ok := p.keptMTU(101, "pve1"); !ok || mtu != 1400 {
		t.Errorf("kept %d, %v", mtu, ok)
	}
	if _, ok := p.keptMTU(101, "pve2"); ok {
		t.Error("a VM that moved to another node kept its size")
	}
}

func TestListedVMReadsFreshAfterACachedList(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	vms := []map[string]any{{"vmid": 101, "node": "pve1", "pool": "p"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if err := json.NewEncoder(w).Encode(map[string]any{"data": vms}); err != nil {
			panic(err)
		}
	}))
	t.Cleanup(srv.Close)
	c := proxmox.NewClient(srv.URL + "/api2/json")
	var list []resourceVM
	if err := pve.ListVMs(t.Context(), c, &list); err != nil || len(list) != 1 {
		t.Fatalf("list %v, %v", list, err)
	}
	mu.Lock()
	vms = nil
	mu.Unlock()
	if _, listed, err := listedVM(t.Context(), c, 101); err != nil || listed {
		t.Errorf("a VM destroyed a moment ago is listed: %v, %v", listed, err)
	}
}
