package ui

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestUsageOfVMs(t *testing.T) {
	t.Parallel()
	running := pve.Member{Status: vmRunning, CPU: 0.5, Cores: 4, Memory: 3, MaxMem: 8, MaxDisk: 40}
	stopped := pve.Member{Status: "stopped", Cores: 4, MaxMem: 8, MaxDisk: 40}
	template := pve.Member{Status: "stopped", Template: 1, Cores: 2, MaxMem: 2}
	want := &usageView{CPU: 2, Cores: 8, Memory: 3, MaxMemory: 16, Disk: 80}
	if got := usageOf([]pve.Member{running, stopped, template}); !reflect.DeepEqual(got, want) {
		t.Errorf("usage %+v, want %+v", got, want)
	}
	for name, vms := range map[string][]pve.Member{
		"no VMs": nil, "a template alone": {template}, "a node not reporting": {running, {Status: pve.StatusUnknown}},
	} {
		if got := usageOf(vms); got != nil {
			t.Errorf("%s: usage %+v, want unknown", name, got)
		}
	}
}

func TestClusterListReadsTheVMsOnceForEveryCluster(t *testing.T) {
	t.Parallel()
	const clusters = 20
	objects := make([]client.Object, 0, clusters)
	for i := range clusters {
		objects = append(objects, cluster("default", "c"+strconv.Itoa(i)))
	}
	h := newHarness(t, objects...)
	h.accounts.members = []pve.Member{
		{VMID: 100, Node: "pve2", Pool: "kubehenge/default.c0", Status: vmRunning, CPU: 0.25, Cores: 4, Memory: 2, MaxMem: 8},
		{VMID: 101, Node: "pve1", Pool: "kubehenge/default.c0", Status: "stopped", Cores: 4, MaxMem: 8},
	}
	b := h.browser()
	b.signIn("admin@pve")
	rec := b.do("GET", "/api/clusters", "")
	expect(t, rec, http.StatusOK)
	var views []clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != clusters || h.accounts.vmReads != 1 {
		t.Fatalf("%d clusters with %d reads, want %d with one", len(views), h.accounts.vmReads, clusters)
	}
	for i := range views {
		v := &views[i]
		// A pool with no VM the user sees has no figures.
		var want *usageView
		var hosts []string
		if v.Name == "c0" {
			want, hosts = &usageView{CPU: 1, Cores: 8, Memory: 2, MaxMemory: 16}, []string{"pve1", "pve2"}
		}
		if !reflect.DeepEqual(v.Usage, want) || !reflect.DeepEqual(v.Hosts, hosts) {
			t.Errorf("%s: usage %+v on %v, want %+v on %v", v.Name, v.Usage, v.Hosts, want, hosts)
		}
	}
}
