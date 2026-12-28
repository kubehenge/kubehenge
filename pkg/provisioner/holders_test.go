package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// fakeHolders stands in for Proxmox VE with a cluster's pool of holder VMs, and the cluster's
// volume owner, VM 4242, which is never a holder.
type fakeHolders struct {
	mu sync.Mutex
	// vms are the pool's VMs by VMID: their node, name and configuration.
	vms map[int]*fakeVM
	// unlisted VMs exist but are not in the pool's listing yet.
	unlisted map[int]bool
	// offline nodes do not report: their VMs are listed without a name and answer nothing.
	offline map[string]bool
	// unreadable VMs answer no read of their configuration.
	unreadable map[int]bool
	// members are the nodes the Proxmox VE cluster lists.
	members []string
	// forbidden VMs answer 403, gone ones too and are no longer in the cluster's resources.
	forbidden, gone map[int]bool
	next            int
	// created are the VMs created, as "<vmid>@<node>"; deleted those destroyed, with their query.
	created, deleted []string
	// failDeletes is how many of the first delete requests Proxmox VE refuses, as with a broken storage.
	failDeletes int
	// deleteQueries holds the query of every delete request, refused or not.
	deleteQueries []string
}

type fakeVM struct {
	node, name string
	config     map[string]any
}

func newFakeHolders(n Names) *fakeHolders {
	return &fakeHolders{
		vms:      map[int]*fakeVM{4242: {node: "pve1", name: n.VolumeOwner, config: map[string]any{"unused0": "local:vm-4242-disk-0"}}},
		unlisted: map[int]bool{},
		offline:  map[string]bool{},
		next:     200,
	}
}

func (f *fakeHolders) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(data any) {
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
	path := strings.Split(strings.TrimPrefix(r.URL.Path, "/api2/json/"), "/")
	body := url.Values{}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		var fields map[string]any
		if json.Unmarshal(raw, &fields) == nil {
			for k, v := range fields {
				body.Set(k, fmt.Sprint(v))
			}
		}
	}
	switch {
	case path[0] == "access":
		reply(nil)
	case r.URL.Path == "/api2/json"+pve.ClusterMembersPath:
		members := make([]map[string]any, 0, len(f.members))
		for _, node := range f.members {
			members = append(members, map[string]any{"node": node})
		}
		reply(members)
	case path[0] == "pools":
		var members []map[string]any
		for vmid, vm := range f.vms {
			if !f.unlisted[vmid] {
				member := map[string]any{"type": "qemu", "vmid": vmid, "node": vm.node}
				if !f.offline[vm.node] {
					member["name"] = vm.name
				}
				members = append(members, member)
			}
		}
		reply([]any{map[string]any{"members": members}})
	case r.URL.Path == "/api2/json/cluster/resources":
		guests := make([]map[string]any, 0, len(f.vms))
		for vmid, vm := range f.vms {
			if f.gone[vmid] {
				continue
			}
			guests = append(guests, map[string]any{"type": "qemu", "vmid": vmid, "node": vm.node, "tags": vm.config["tags"]})
		}
		reply(guests)
	case r.URL.Path == "/api2/json/cluster/nextid":
		reply(strconv.Itoa(f.next))
	case len(path) == 3 && path[2] == "qemu" && r.Method == http.MethodPost:
		vmid, _ := strconv.Atoi(body.Get("vmid"))
		f.vms[vmid] = &fakeVM{node: path[1], name: body.Get("name"), config: map[string]any{"name": body.Get("name")}}
		f.unlisted[vmid] = true
		f.created = append(f.created, fmt.Sprintf("%d@%s", vmid, path[1]))
		f.next++
		reply("UPID:create")
	case len(path) >= 4 && path[2] == "tasks":
		reply(map[string]any{"status": "stopped", "exitstatus": "OK"})
	case len(path) >= 4 && path[2] == "qemu":
		if vmid, _ := strconv.Atoi(path[3]); f.forbidden[vmid] || f.gone[vmid] {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		f.serveVM(w, r, path, body, reply)
	default:
		http.NotFound(w, r)
	}
}

// serveVM answers a call to one VM. The caller holds f.mu.
func (f *fakeHolders) serveVM(w http.ResponseWriter, r *http.Request, path []string, body url.Values, reply func(any)) {
	vmid, _ := strconv.Atoi(path[3])
	vm, ok := f.vms[vmid]
	if f.offline[path[1]] {
		http.Error(w, "No route to host", http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodGet && f.unreadable[vmid] {
		http.Error(w, "got timeout", http.StatusInternalServerError)
		return
	}
	if !ok || vm.node != path[1] {
		http.Error(w, fmt.Sprintf("Configuration file 'nodes/%s/qemu-server/%d.conf' does not exist", path[1], vmid), http.StatusInternalServerError)
		return
	}
	switch {
	case r.Method == http.MethodDelete && len(path) == 4:
		f.deleteQueries = append(f.deleteQueries, fmt.Sprintf("%d %s", vmid, r.URL.RawQuery))
		if len(f.deleteQueries) <= f.failDeletes {
			http.Error(w, "storage 'broken' is not online", http.StatusInternalServerError)
			return
		}
		delete(f.vms, vmid)
		f.deleted = append(f.deleted, fmt.Sprintf("%d %s", vmid, r.URL.RawQuery))
		reply("UPID:destroy")
	case r.Method == http.MethodPut:
		for k := range body {
			vm.config[k] = body.Get(k)
		}
		if name := body.Get("name"); name != "" {
			vm.name = name
		}
		reply(nil)
	default:
		reply(vm.config)
	}
}

func (f *fakeHolders) holder(vmid int, node string, unused int, n Names) {
	config := map[string]any{"name": n.VolumeHolders(), "tags": holderTags}
	for i := range unused {
		config["unused"+strconv.Itoa(i)] = fmt.Sprintf("local:vm-%d-disk-%d", vmid, i)
	}
	f.vms[vmid] = &fakeVM{node: node, name: n.VolumeHolders(), config: config}
}

func holdersProxmox(t *testing.T, f *fakeHolders) *Proxmox {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &Proxmox{Client: proxmox.NewClient(srv.URL + "/api2/json")}
}

func TestEnsureVolumeHoldersGivesEachNodeRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 3, webNames)
	f.holder(101, "pve2", holderFull, webNames)
	p := holdersProxmox(t, f)

	if err := p.EnsureVolumeHolders(ctx, webNames, []string{"pve1", "pve2", "pve3"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"200@pve2", "201@pve3"}; !slices.Equal(f.created, want) {
		t.Errorf("created %v, want a holder where none had room: %v", f.created, want)
	}
	for _, vmid := range []int{200, 201} {
		vm := f.vms[vmid]
		if vm.name != webNames.VolumeHolders() || vm.config["tags"] != holderTags || !strings.Contains(fmt.Sprint(vm.config["description"]), webNames.Pool) {
			t.Errorf("holder %d: %s %v", vmid, vm.name, vm.config)
		}
	}

	// Proxmox VE has not listed the new holders yet. They count all the same.
	if err := p.EnsureVolumeHolders(ctx, webNames, []string{"pve1", "pve2", "pve3"}); err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 2 {
		t.Errorf("created %v; the holders not yet listed were made again", f.created)
	}
}

func TestRemoveEmptyVolumeHoldersLeavesThoseWithDisks(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 0, webNames)
	f.holder(101, "pve2", 1, webNames)
	f.holder(102, "pve2", 0, webNames)
	f.vms[102].config["scsi0"] = "local:vm-102-disk-0,size=1G"
	p := holdersProxmox(t, f)

	if _, err := p.RemoveEmptyVolumeHolders(context.Background(), webNames); err != nil {
		t.Fatal(err)
	}
	if len(f.deleted) != 1 || !strings.HasPrefix(f.deleted[0], "100 ") {
		t.Errorf("deleted %v, want only the empty holder 100", f.deleted)
	}
	if _, ok := f.vms[4242]; !ok {
		t.Error("the volume owner went with the holders")
	}
}

func TestAGoneHolderIsLeftOutButNotAForbiddenOne(t *testing.T) {
	t.Parallel()
	reads := map[string]func(*Proxmox) error{
		"room": func(p *Proxmox) error {
			return p.EnsureVolumeHolders(t.Context(), webNames, []string{"pve1"})
		},
		"empty": func(p *Proxmox) error {
			all, err := p.RemoveEmptyVolumeHolders(t.Context(), webNames)
			if err == nil && !all {
				err = errors.New("a holder was not read")
			}
			return err
		},
		"storages": func(p *Proxmox) error {
			_, unread, err := p.usedStorages(t.Context(), webNames, nil, map[int]string{4242: "pve1"})
			if err == nil && len(unread) > 0 {
				err = errors.New("a VM was not read")
			}
			return err
		},
	}
	for name, read := range reads {
		for _, gone := range []bool{true, false} {
			f := newFakeHolders(webNames)
			f.holder(100, "pve1", 0, webNames)
			if gone {
				f.gone = map[int]bool{100: true}
			} else {
				f.forbidden = map[int]bool{100: true}
			}
			err := read(holdersProxmox(t, f))
			if gone && err != nil {
				t.Errorf("%s: a gone holder gave %v", name, err)
			}
			if !gone && err == nil {
				t.Errorf("%s: a forbidden holder went unnoticed", name)
			}
		}
	}
}

func TestRemoveVolumeHoldersDestroysTheirCopies(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 2, webNames)
	f.holder(101, "pve2", 0, webNames)
	p := holdersProxmox(t, f)

	if err := p.removeVolumeHolders(context.Background(), webNames, nil); err != nil {
		t.Fatal(err)
	}
	slices.Sort(f.deleted)
	want := []string{"100 purge=1&destroy-unreferenced-disks=1", "101 purge=1&destroy-unreferenced-disks=1"}
	if !slices.Equal(f.deleted, want) {
		t.Errorf("deleted %v, want %v", f.deleted, want)
	}
	if _, ok := f.vms[4242]; !ok {
		t.Error("the volume owner went with the holders")
	}
}

// A destroy searches for unreferenced disks first. One failure is retried with purge alone, and a
// second is returned.
func TestDestroyVMRetriesOnceWithoutTheStorageSearch(t *testing.T) {
	t.Parallel()
	const search, plain = "100 purge=1&destroy-unreferenced-disks=1", "100 purge=1"
	for _, tc := range []struct {
		name    string
		fail    int
		queries []string
		failed  bool
	}{
		{"first try succeeds", 0, []string{search}, false},
		{"first try fails", 1, []string{search, plain}, false},
		{"both fail", 2, []string{search, plain}, true},
	} {
		for _, site := range []string{"holders", "volume owner"} {
			t.Run(tc.name+", "+site, func(t *testing.T) {
				t.Parallel()
				f := newFakeHolders(webNames)
				f.holder(100, "pve1", 0, webNames)
				f.failDeletes = tc.fail
				p := holdersProxmox(t, f)
				var err error
				if site == "holders" {
					err = p.destroyVolumeHolders(context.Background(), []holderVM{{node: "pve1", vmid: 100}})
				} else {
					err = p.destroyVM(context.Background(), "pve1", 100)
				}
				if (err != nil) != tc.failed || !slices.Equal(f.deleteQueries, tc.queries) {
					t.Errorf("got %v with requests %v, want failure %v with %v", err, f.deleteQueries, tc.failed, tc.queries)
				}
			})
		}
	}
}

func TestHoldsDisks(t *testing.T) {
	t.Parallel()
	for config, want := range map[string]bool{
		`{"name":"x","tags":"a"}`:          false,
		`{"unused0":"local:vm-1-disk-0"}`:  true,
		`{"scsi12":"local:vm-1-disk-0"}`:   true,
		`{"efidisk0":"local:vm-1-disk-0"}`: true,
		`{"scsihw":"virtio-scsi-pci"}`:     false,
		`{"sata":"x"}`:                     false,
	} {
		var c map[string]any
		if err := json.Unmarshal([]byte(config), &c); err != nil {
			t.Fatal(err)
		}
		if got := holdsDisks(c); got != want {
			t.Errorf("%s: %t, want %t", config, got, want)
		}
	}
}

func TestEnsureVolumeHoldersKeepsTagsAnAdministratorAdded(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 3, webNames)
	f.vms[100].config["tags"] = "backup;kubehenge"
	p := holdersProxmox(t, f)
	if err := p.EnsureVolumeHolders(context.Background(), webNames, []string{"pve1"}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(f.vms[100].config["tags"]); got != "backup;kubehenge;"+volumeCopiesTag {
		t.Errorf("tags %q, want the administrator's tag kept", got)
	}
}

func TestEnsureVolumeHoldersDescribesAHolderThatLacksIts(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 3, webNames)
	p := holdersProxmox(t, f)
	if err := p.EnsureVolumeHolders(context.Background(), webNames, []string{"pve1"}); err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 0 {
		t.Errorf("created %v", f.created)
	}
	if vm := f.vms[100]; vm.config["tags"] != holderTags || !strings.Contains(fmt.Sprint(vm.config["description"]), webNames.Pool) {
		t.Errorf("holder 100: %v", vm.config)
	}
}

func TestRenamedHolderIsFoundAndNamedAgain(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 3, webNames)
	f.vms[100].name = "my-vm"
	f.vms[100].config["name"] = "my-vm"
	f.vms[100].config["description"] = holderDescription(webNames) + " made for its volume snapshots."
	p := holdersProxmox(t, f)

	if err := p.EnsureVolumeHolders(context.Background(), webNames, []string{"pve1"}); err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 0 {
		t.Errorf("created %v; a second holder was made beside the renamed one", f.created)
	}
	if f.vms[100].name != webNames.VolumeHolders() {
		t.Errorf("holder 100 is named %q", f.vms[100].name)
	}
}

// Proxmox VE sends no name for a VM on a node that does not report, so only its tags tell a holder.
func TestAHolderOnANodeThatIsDownIsStillAHolder(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 3, webNames)
	f.offline["pve1"] = true
	p := holdersProxmox(t, f)

	if err := p.EnsureVolumeHolders(context.Background(), webNames, []string{"pve1"}); err == nil || len(f.created) != 0 {
		t.Errorf("err %v, created %v, want no second holder", err, f.created)
	}
	if err := p.removeVolumeHolders(context.Background(), webNames, nil); err == nil {
		t.Error("the cluster's removal left the holder behind")
	}
}

func TestATaggedVMThatIsNotTheClustersHolderStays(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 1, webNames)
	f.vms[100].name = "my-vm"
	f.holder(101, "pve1", 1, webNames)
	f.vms[101].name = "other-copies"
	f.vms[101].config["name"] = "other-copies"
	f.vms[101].config["description"] = "Holds copies of the persistent volumes of Kubernetes cluster other, made for it."
	f.vms[100].config["name"] = "my-vm"
	p := holdersProxmox(t, f)

	if err := p.removeVolumeHolders(context.Background(), webNames, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.deleted) != 0 {
		t.Errorf("deleted %v, want neither a hand-tagged VM nor another cluster's holder", f.deleted)
	}
}
