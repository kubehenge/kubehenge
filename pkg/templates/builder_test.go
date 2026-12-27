package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const testPool = "kubehenge-templates"

// fakeCluster serves the parts of the Proxmox VE API the template lookups and Delete read. Its
// resource view answers with each of views in turn and then keeps to the last, the way Proxmox
// VE's lagging view can disagree from one request to the next. configs holds each VM's
// configuration by VM ID, which is always current, and a VM without one does not exist.
type fakeCluster struct {
	t       *testing.T
	mu      sync.Mutex
	views   [][]map[string]any
	configs map[int]map[string]any
	served  []time.Time // when each answer of the resource view was given
	deleted []int
	// deleteQueries holds the query of each delete, and failDeletes how many of the first ones the
	// task of which fails.
	deleteQueries []string
	failDeletes   int
	created       []map[string]any // the parameters of each VM created, in turn
	nextIDs       []int            // what /cluster/nextid answers, in turn
	// unstarted are VM IDs whose create task Proxmox VE kills before it runs, leaving the VM
	// locked for creation.
	unstarted map[int]bool
	// unreachable are VM IDs on a node that pveproxy cannot reach: the answer to their
	// configuration is a 595, whatever the resource view says.
	unreachable map[int]bool
	// forbidden are VM IDs whose configuration answers 403.
	forbidden map[int]bool
	reads     int // configuration reads served
	// late are VM IDs that /cluster/nextid?vmid= still calls free although a VM holds them, as when
	// another client takes the ID between the check and the create.
	late map[int]bool
	// nodeTime is what the node's clock reads, as /nodes/pve1/time answers.
	nodeTime time.Time
}

func (f *fakeCluster) configReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

var (
	qemuPath = regexp.MustCompile(`^/nodes/[^/]+/qemu/(\d+)(/config|/status/current)?$`)
	taskPath = regexp.MustCompile(`^/nodes/[^/]+/tasks/[^/]+/status$`)
)

func (f *fakeCluster) servedAt() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.served)
}

func (f *fakeCluster) deletedVMs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deleted)
}

func (f *fakeCluster) client() *proxmox.Client {
	f.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	f.t.Cleanup(srv.Close)
	return proxmox.NewClient(srv.URL+"/api2/json", proxmox.WithHTTPClient(&http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		// pve.Connect's client fails on a 595 with this error, which go-proxmox would not.
		if err == nil && resp.StatusCode == 595 {
			_ = resp.Body.Close()
			return nil, &pve.APIError{Method: r.Method, Path: r.URL.Path, Status: resp.Status}
		}
		return resp, err
	})}))
}

// memoryClient reaches the fake without a network, for tests run in a synctest bubble, where time
// moves only while every goroutine waits: a socket would hold that up.
func (f *fakeCluster) memoryClient() *proxmox.Client {
	return proxmox.NewClient("http://fake/api2/json", proxmox.WithHTTPClient(&http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		f.handle(w, r)
		return w.Result(), nil
	})}))
}

type roundTrip func(*http.Request) (*http.Response, error)

func (rt roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

// handle records each delete's query, and refuses the first failDeletes of them as Proxmox VE does
// when a storage is offline.
func (f *fakeCluster) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		f.mu.Lock()
		f.deleteQueries = append(f.deleteQueries, r.URL.RawQuery)
		refused := len(f.deleteQueries) <= f.failDeletes
		f.mu.Unlock()
		if refused {
			f.refuse(w, "storage 'broken' is not online")
			return
		}
	}
	f.serve(w, r)
}

func (f *fakeCluster) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	var data any
	static := map[string]any{
		"/cluster/status": []any{}, "/nodes/pve1/status": map[string]any{}, "/nodes/pve1/storage": []any{},
		"/pools":           []any{map[string]any{"poolid": testPool}},
		"/nodes/pve1/time": map[string]any{"time": f.nodeTime.Unix()},
	}
	switch m := qemuPath.FindStringSubmatch(path); {
	case static[path] != nil:
		data = static[path]
	case path == "/cluster/nextid" && r.URL.Query().Get("vmid") != "":
		id, _ := strconv.Atoi(r.URL.Query().Get("vmid"))
		if _, taken := f.configs[id]; taken && !f.late[id] {
			// As Proxmox VE answers: 400, with the fault under the parameter.
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"data":null,"errors":{"vmid":"VM %d already exists"},"message":"Parameter verification failed."}`, id)
			return
		}
		data = nil
	case path == "/cluster/nextid" && len(f.nextIDs) > 0:
		data = strconv.Itoa(f.nextIDs[0])
		f.nextIDs = f.nextIDs[1:]
	case path == "/cluster/resources":
		data = f.views[min(len(f.served), len(f.views)-1)]
		f.served = append(f.served, time.Now())
	case taskPath.MatchString(path):
		data = map[string]any{"status": "stopped", "exitstatus": "OK"}
	case path == "/nodes/pve1/qemu" && r.Method == http.MethodPost:
		params := f.body(r)
		vmid, ok := params["vmid"].(float64)
		if !ok {
			f.t.Errorf("a VM created without a VM ID: %v", params)
		}
		if _, taken := f.configs[int(vmid)]; taken {
			f.refuse(w, fmt.Sprintf("unable to create VM %d - VM %d already exists on node 'pve1'", int(vmid), int(vmid)))
			return
		}
		if f.unstarted[int(vmid)] {
			f.configs[int(vmid)] = map[string]any{"lock": "create"}
			f.refuse(w, "got no worker upid - start worker failed")
			return
		}
		f.created = append(f.created, params)
		f.configs[int(vmid)] = maps.Clone(params)
		data = fmt.Sprintf("UPID:pve1:00001234:00005678:6700AB12:qmcreate:%d:root@pam:", int(vmid))
	case m != nil:
		vmid, err := strconv.Atoi(m[1])
		if err != nil {
			f.t.Error(err)
		}
		if f.unreachable[vmid] {
			w.WriteHeader(595)
			return
		}
		if f.forbidden[vmid] {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		c, ok := f.configs[vmid]
		if !ok {
			f.missing(w, vmid)
			return
		}
		switch {
		case r.Method == http.MethodDelete && m[2] == "":
			delete(f.configs, vmid)
			f.deleted = append(f.deleted, vmid)
			data = fmt.Sprintf("UPID:pve1:00001234:00005678:6700AB12:qmdestroy:%d:root@pam:", vmid)
		case r.Method == http.MethodPost && m[2] == "/config":
			maps.Copy(c, f.body(r))
			data = fmt.Sprintf("UPID:pve1:00001234:00005678:6700AB12:qmconfig:%d:root@pam:", vmid)
		case m[2] == "/config":
			f.reads++
			data = c
		case m[2] == "/status/current":
			status := map[string]any{"vmid": vmid, "name": c["name"], "status": "stopped"}
			// Proxmox VE names the flag only for a template.
			if c["template"] == 1 || c["template"] == float64(1) {
				status["template"] = 1
			}
			data = status
		default:
			f.t.Errorf("unexpected %s %s", r.Method, path)
		}
	default:
		f.t.Errorf("unexpected %s %s", r.Method, path)
		http.NotFound(w, r)
		return
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		f.t.Error(err)
	}
}

func (f *fakeCluster) body(r *http.Request) map[string]any {
	var params map[string]any
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		f.t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	return params
}

// missing answers as Proxmox VE does for a VM without a configuration: a 500 whose status line,
// not its body, says why.
func (f *fakeCluster) missing(w http.ResponseWriter, vmid int) {
	f.refuse(w, fmt.Sprintf("Configuration file 'nodes/pve1/qemu-server/%d.conf' does not exist", vmid))
}

func (f *fakeCluster) refuse(w http.ResponseWriter, reason string) {
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		f.t.Error(err)
		return
	}
	defer func() { _ = conn.Close() }()
	_, err = fmt.Fprintf(buf, "HTTP/1.1 500 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", reason)
	if err == nil {
		err = buf.Flush()
	}
	if err != nil {
		f.t.Error(err)
	}
}

// clusterVMs serves a resource view that always shows vms, each with a configuration that agrees.
func clusterVMs(t *testing.T, vms ...map[string]any) *proxmox.Client {
	t.Helper()
	return (&fakeCluster{t: t, views: [][]map[string]any{vms}, configs: configsOf(vms...)}).client()
}

func configsOf(vms ...map[string]any) map[int]map[string]any {
	configs := map[int]map[string]any{}
	for _, vm := range vms {
		vmid, ok := vm["vmid"].(int)
		if !ok {
			panic(fmt.Sprintf("VM %v has no integer vmid", vm))
		}
		configs[vmid] = map[string]any{"digest": "0123abcd", "name": vm["name"], "tags": vm["tags"], "template": vm["template"]}
	}
	return configs
}

func template(vmid int, name, tags, pool string) map[string]any {
	vm := map[string]any{"vmid": vmid, "node": "pve1", "name": name, "tags": tags, "template": 1, "type": "qemu"}
	if pool != "" {
		vm["pool"] = pool
	}
	return vm
}

// shownAs is vm as a lagging resource view may show it, with another name and template flag.
func shownAs(vm map[string]any, name string, template int) map[string]any {
	out := maps.Clone(vm)
	out["name"] = name
	out["template"] = template
	return out
}

func rke2(t *testing.T) (Template, string) {
	t.Helper()
	tmpl, err := Plan(&Request{Distribution: RKE2})
	if err != nil {
		t.Fatal(err)
	}
	return tmpl, strings.Join(tmpl.Tags, ";")
}

func TestFindLooksOnlyInTheBuildersPool(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	elsewhere := template(101, tmpl.Name, tags, "")
	inPool := template(201, tmpl.Name, tags, testPool)
	other := template(202, "kubehenge-talos", "kubehenge;talos-v1.14.4", testPool)
	ctx := t.Context()

	b := &Builder{Client: clusterVMs(t, elsewhere, other), Pool: testPool}
	if _, err := b.Find(ctx, &tmpl); !errors.Is(err, ErrNoTemplate) {
		t.Errorf("with the template only outside the pool, Find gave %v, want ErrNoTemplate", err)
	}
	if list, listErr := b.List(ctx); listErr != nil || len(list) != 1 || list[0].VMID != 202 {
		t.Errorf("List gave %v, %v; want the pool's template 202 alone", list, listErr)
	}

	b = &Builder{Client: clusterVMs(t, elsewhere, inPool, other), Pool: testPool}
	found, err := b.Find(ctx, &tmpl)
	if err != nil || found.VMID != 201 {
		t.Errorf("Find gave %v, %v; want the pool's 201", found, err)
	}

	b = &Builder{Client: clusterVMs(t, elsewhere, inPool, other)}
	if _, err := b.Find(ctx, &tmpl); err == nil || !strings.Contains(err.Error(), "2 templates carry") {
		t.Errorf("without a pool, Find gave %v, want both templates refused as ambiguous", err)
	}
	if list, err := b.List(ctx); err != nil || len(list) != 3 {
		t.Errorf("without a pool, List gave %d templates, %v; want all 3", len(list), err)
	}
}

func TestInventoryNamesTheStoragesOfThePoolsTemplates(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	first := template(201, tmpl.Name, tags, testPool)
	second := template(202, "kubehenge-talos", "kubehenge;talos-v1.14.4", testPool)
	elsewhere := template(101, tmpl.Name, tags, "")
	configs := configsOf(first, second, elsewhere)
	configs[201]["scsi0"] = "ceph:base-201-disk-0,discard=on,size=30G"
	configs[201]["ide2"] = "none,media=cdrom"
	configs[201]["efidisk0"] = "nvme:base-201-disk-1,efitype=4m,size=4M"
	configs[202]["virtio0"] = "ceph:base-202-disk-0,size=10G"
	configs[202]["ide0"] = "local-lvm:base-202-cloudinit,media=cdrom"
	configs[101]["scsi0"] = "elsewhere:base-101-disk-0,size=30G"
	vms := []map[string]any{first, second, elsewhere}
	b := &Builder{Client: (&fakeCluster{t: t, views: [][]map[string]any{vms}, configs: configs}).client(), Pool: testPool}

	inv, err := b.Inventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Templates) != 2 || !slices.Equal(inv.Sites[0].Storages, []string{"ceph", "nvme"}) || !slices.Equal(inv.Sites[1].Storages, []string{"ceph", "local-lvm"}) {
		t.Errorf("Inventory gave %d templates on %v", len(inv.Templates), inv.Sites)
	}
}

func TestSiteCacheReadsEachTemplateConfigurationOnce(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	first := template(201, tmpl.Name, tags, testPool)
	second := template(202, "kubehenge-talos", "kubehenge;talos-v1.14.4", testPool)
	configs := configsOf(first, second)
	configs[201]["scsi0"] = "ceph:base-201-disk-0,size=30G"
	configs[202]["scsi0"] = "nvme:base-202-disk-0,size=10G"
	f := &fakeCluster{t: t, views: [][]map[string]any{{first, second}, {first}}, configs: configs}
	cache := &SiteCache{}
	b := &Builder{Client: f.client(), Pool: testPool, SiteCache: cache}

	inv, err := b.Inventory(t.Context())
	if err != nil || len(inv.Templates) != 2 || f.configReads() != 2 {
		t.Fatalf("first Inventory = %d templates, %d config reads, %v; want 2 and 2", len(inv.Templates), f.configReads(), err)
	}
	inv, err = b.Inventory(t.Context())
	if err != nil || len(inv.Templates) != 1 || f.configReads() != 2 {
		t.Fatalf("second Inventory = %d templates, %d config reads, %v; want 1 and no new read", len(inv.Templates), f.configReads(), err)
	}
	if inv.Templates[0].Name != tmpl.Name || !slices.Equal(inv.Sites[0].Storages, []string{"ceph"}) {
		t.Errorf("cached template = %s on %v, want %s on ceph", inv.Templates[0].Name, inv.Sites[0].Storages, tmpl.Name)
	}
	if cache.Len() != 1 {
		t.Errorf("the cache holds %d templates after one left the listing, want 1", cache.Len())
	}
}

func TestDiskStorage(t *testing.T) {
	t.Parallel()
	for disk, want := range map[string]string{
		"ceph:base-201-disk-0,size=30G":     "ceph",
		"local:iso/debian.iso,media=cdrom":  "local",
		"none,media=cdrom":                  "",
		"/dev/disk/by-id/ata-disk,backup=0": "",
		"":                                  "",
	} {
		if got := diskStorage(disk); got != want {
			t.Errorf("diskStorage(%q) = %q, want %q", disk, got, want)
		}
	}
}

// The resource view shows a template converted a moment ago as no template at all, and under a
// name it no longer has. Its configuration says what it is.
func TestLookupsTakeATemplateFromItsConfiguration(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	converted := template(101, tmpl.Name, tags, testPool)
	f := &fakeCluster{t: t, views: [][]map[string]any{{shownAs(converted, "", 0)}}, configs: configsOf(converted)}
	b := &Builder{Client: f.client(), Pool: testPool}
	ctx := t.Context()

	found, err := b.Find(ctx, &tmpl)
	if err != nil || found.VMID != 101 || found.Name != tmpl.Name || found.Template != 1 {
		t.Errorf("Find gave %v, %v; want template 101 named %s", found, err, tmpl.Name)
	}
	if list, listErr := b.List(ctx); listErr != nil || len(list) != 1 || list[0].Name != tmpl.Name {
		t.Errorf("List gave %v, %v; want template 101 named %s", list, listErr, tmpl.Name)
	}
	if err = b.checkNotInProgress(ctx, &tmpl); err != nil {
		t.Errorf("checkNotInProgress refused the finished template: %v", err)
	}
	id, err := b.Delete(ctx, &tmpl)
	if err != nil || id != 101 {
		t.Errorf("Delete gave %d, %v; want 101 removed", id, err)
	}
	if deleted := f.deletedVMs(); !slices.Equal(deleted, []int{101}) {
		t.Errorf("Delete removed VMs %v, want 101", deleted)
	}
}

// After a VM ID is reused, the view shows the new VM with the removed template's name and flag
// until the node's next status round.
func TestLookupsSeeThroughAReusedVMID(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	building := template(101, tmpl.Name, "kubehenge;kubehenge-building", testPool)
	building["template"] = 0
	converting := template(102, tmpl.Name, tags, testPool)
	converting["template"] = 0
	view := []map[string]any{shownAs(building, "kubehenge-talos-v1.14.4", 1), shownAs(converting, "kubehenge-talos-v1.14.3", 1)}
	b := &Builder{Client: (&fakeCluster{t: t, views: [][]map[string]any{view}, configs: configsOf(building, converting)}).client(), Pool: testPool}
	ctx := t.Context()

	if found, err := b.Find(ctx, &tmpl); !errors.Is(err, ErrNoTemplate) {
		t.Errorf("Find gave %v, %v; want ErrNoTemplate for VMs not yet templates", found, err)
	}
	if list, err := b.List(ctx); err != nil || len(list) != 0 {
		t.Errorf("List gave %v, %v; want nothing", list, err)
	}
	if err := b.checkNotInProgress(ctx, &tmpl); err == nil || !strings.Contains(err.Error(), "already named") {
		t.Errorf("checkNotInProgress gave %v; want the build in progress refused", err)
	}
}

// A VM removed between listing and reading its configuration is no template and no build.
func TestLookupsSkipAVMRemovedSinceTheListing(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	gone := template(101, tmpl.Name, tags, testPool)
	other := template(202, "kubehenge-talos", "kubehenge;talos-v1.14.4", testPool)
	view := []map[string]any{gone, shownAs(gone, tmpl.Name, 0), other}
	view[1]["vmid"] = 102
	b := &Builder{Client: (&fakeCluster{t: t, views: [][]map[string]any{view}, configs: configsOf(other)}).client(), Pool: testPool}
	ctx := t.Context()

	if found, err := b.Find(ctx, &tmpl); !errors.Is(err, ErrNoTemplate) {
		t.Errorf("Find gave %v, %v; want ErrNoTemplate", found, err)
	}
	if list, err := b.List(ctx); err != nil || len(list) != 1 || list[0].VMID != 202 {
		t.Errorf("List gave %v, %v; want 202 alone", list, err)
	}
	if err := b.checkNotInProgress(ctx, &tmpl); err != nil {
		t.Errorf("checkNotInProgress refused over removed VMs: %v", err)
	}
	if id, err := b.Delete(ctx, &tmpl); err != nil || id != 0 {
		t.Errorf("Delete gave %d, %v; want nothing to remove", id, err)
	}
}

// A token without rights on / is refused, not told "does not exist", for a VM that is gone.
func TestListLeavesOutAGoneVMButNotAForbiddenOne(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	refused := template(101, tmpl.Name, tags, testPool)
	other := template(202, "kubehenge-talos", "kubehenge;talos-v1.14.4", testPool)
	for name, gone := range map[string]bool{"gone": true, "forbidden": false} {
		views := [][]map[string]any{{refused, other}}
		if gone {
			views = append(views, []map[string]any{other})
		}
		f := &fakeCluster{t: t, views: views, configs: configsOf(refused, other), forbidden: map[int]bool{101: true}}
		list, err := (&Builder{Client: f.client(), Pool: testPool}).List(t.Context())
		if gone && (err != nil || len(list) != 1 || list[0].VMID != 202) {
			t.Errorf("%s: List gave %v, %v; want 202 alone", name, list, err)
		}
		if !gone && !errors.Is(err, proxmox.ErrNotAuthorized) {
			t.Errorf("%s: List gave %v, %v; want the refusal", name, list, err)
		}
	}
}

// Successive answers of the view showed a new template, then not, then again. Each Create must
// find the one template rather than build a second.
func TestCreateFindsATemplateTheViewFlaps(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	converted := template(101, tmpl.Name, tags, testPool)
	views := [][]map[string]any{{converted}, {shownAs(converted, tmpl.Name, 0)}, {converted}}
	// Sources that can reach nothing, so a Create that went on to build fails rather than
	// downloads.
	b := &Builder{
		Client:  (&fakeCluster{t: t, views: views, configs: configsOf(converted)}).client(),
		Sources: &Sources{HTTP: &http.Client{}},
		Pool:    testPool,
	}
	for range views {
		if id, err := b.Create(t.Context(), &tmpl); err != nil || id != 101 {
			t.Fatalf("Create gave %d, %v; want the existing template 101", id, err)
		}
	}
}

func TestCreateFreshTakesAnotherVMIDWhenTheOfferedOneIsTaken(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	// VM 100 is created by another build between this build's nextid and its create.
	other := template(100, "kubehenge-k3s-build", tags, testPool)
	f := &fakeCluster{t: t, views: [][]map[string]any{{other}}, configs: configsOf(other), nextIDs: []int{100, 101}}
	client := f.client()
	ctx := t.Context()
	cluster, err := client.Cluster(ctx)
	if err != nil {
		t.Fatal(err)
	}
	node, err := client.Node(ctx, "pve1")
	if err != nil {
		t.Fatal(err)
	}
	b := &Builder{Client: client, Storage: "local-lvm", Pool: testPool}
	vmid, err := b.createFresh(ctx, cluster, node, &tmpl, "local:import/image.qcow2", DefaultHardware(DefaultCPUType), "https://example.test/image.qcow2", nil)
	if err != nil || vmid != 101 {
		t.Fatalf("createFresh gave %d, %v; want VM 101 after 100 was taken", vmid, err)
	}
	if len(f.created) != 1 || f.created[0]["vmid"] != float64(101) {
		t.Errorf("created %v; want VM 101 alone", f.created)
	}
	if f.configs[100]["name"] != "kubehenge-k3s-build" {
		t.Errorf("the other build's VM 100 is now %v", f.configs[100])
	}
	// Clones take onboot over from the template, so the nodes start again with their host.
	if f.created[0]["onboot"] != float64(1) {
		t.Errorf("the template's onboot is %v, want 1", f.created[0]["onboot"])
	}
	// A datacenter backup job that includes every VM leaves the nodes alone.
	if disk, ok := f.created[0]["scsi0"].(string); !ok || !strings.Contains(disk, ",backup=0,") {
		t.Errorf("the template's disk is %v, want backup=0", f.created[0]["scsi0"])
	}
	if f.created[0]["agent"] != "enabled=1,freeze-fs=0" {
		t.Errorf("the template's agent is %v, want no freeze", f.created[0]["agent"])
	}
}

// A create whose task Proxmox VE killed before it ran leaves its VM ID locked. The build goes on
// under the next one and names the locked VM.
func TestCreateFreshTakesAnotherVMIDWhenItsCreateNeverStarted(t *testing.T) {
	t.Parallel()
	tmpl, _ := rke2(t)
	f := &fakeCluster{t: t, views: [][]map[string]any{{}}, configs: map[int]map[string]any{}, nextIDs: []int{100, 101}, unstarted: map[int]bool{100: true}}
	client := f.client()
	ctx := t.Context()
	cluster, err := client.Cluster(ctx)
	if err != nil {
		t.Fatal(err)
	}
	node, err := client.Node(ctx, "pve1")
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	b := &Builder{Client: client, Storage: "local-lvm", Pool: testPool, Log: func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}}
	vmid, err := b.createFresh(ctx, cluster, node, &tmpl, "local:import/image.qcow2", DefaultHardware(DefaultCPUType), "https://example.test/image.qcow2", nil)
	if err != nil || vmid != 101 {
		t.Fatalf("createFresh gave %d, %v; want VM 101 after the create of 100 never started", vmid, err)
	}
	if len(f.created) != 1 || f.created[0]["vmid"] != float64(101) {
		t.Errorf("created %v; want VM 101 alone", f.created)
	}
	if !slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, "qm unlock 100 && qm destroy 100") }) {
		t.Errorf("logged %q; want how to remove the locked VM 100", logged)
	}
}

// A listed template whose VM ID another VM has taken since is left alone, and so is the template
// itself once it is the one under the ID.
func TestDeleteBuildDeletesOnlyTheTemplateListed(t *testing.T) {
	t.Parallel()
	_, tags := rke2(t)
	listed := &proxmox.ClusterResource{ID: "qemu/100", VMID: 100, Node: "pve1", Name: "kubehenge-rke2-build-1", Type: "qemu", Template: 1}
	for _, tc := range []struct {
		name    string
		now     map[string]any
		deleted bool
	}{
		{"another VM took the ID", shownAs(template(100, "kubehenge-rke2-build-1", tags, testPool), "kubehenge-rke2-build-1", 0), false},
		{"another template took the ID", template(100, "kubehenge-k3s-build-2", tags, testPool), false},
		{"the template listed", template(100, "kubehenge-rke2-build-1", tags, testPool), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeCluster{t: t, views: [][]map[string]any{{tc.now}}, configs: configsOf(tc.now)}
			b := &Builder{Client: f.client(), Storage: "local-lvm", Pool: testPool}
			err := b.DeleteBuild(t.Context(), listed)
			if tc.deleted && !slices.Equal(f.deleteQueries, []string{"purge=1"}) {
				t.Errorf("delete queries %v, want purge alone", f.deleteQueries)
			}
			if deleted := slices.Contains(f.deletedVMs(), 100); deleted != tc.deleted || (err == nil) != tc.deleted {
				t.Errorf("DeleteBuild gave %v, deleted %v; want deleted %v", err, deleted, tc.deleted)
			}
		})
	}
}

func TestDiscardRetriesOnceWithPurgeAlone(t *testing.T) {
	t.Parallel()
	_, tags := rke2(t)
	for _, tc := range []struct {
		name    string
		fail    int
		queries []string
		deleted bool
		logged  bool
	}{
		{"first try succeeds", 0, []string{"destroy-unreferenced-disks=1&purge=1"}, true, false},
		{"first try fails", 1, []string{"destroy-unreferenced-disks=1&purge=1", "purge=1"}, true, true},
		{"both fail", 2, []string{"destroy-unreferenced-disks=1&purge=1", "purge=1"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			vm := template(100, "kubehenge-rke2-build-1", tags, testPool)
			f := &fakeCluster{t: t, views: [][]map[string]any{{vm}}, configs: configsOf(vm), failDeletes: tc.fail}
			var logged []string
			b := &Builder{Client: f.client(), Storage: "local-lvm", Pool: testPool, Log: func(format string, args ...any) {
				logged = append(logged, fmt.Sprintf(format, args...))
			}}
			ctx := t.Context()
			node, err := f.client().Node(ctx, "pve1")
			if err != nil {
				t.Fatal(err)
			}
			machine, err := node.VirtualMachine(ctx, 100)
			if err != nil {
				t.Fatal(err)
			}
			b.discard(ctx, node, machine)
			if !slices.Equal(f.deleteQueries, tc.queries) || slices.Contains(f.deletedVMs(), 100) != tc.deleted {
				t.Errorf("logged %q; delete queries %v, deleted %v; want %v, %v", logged, f.deleteQueries, f.deletedVMs(), tc.queries, tc.deleted)
			}
			if said := slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, "may leave some of VM 100") }); said != tc.logged {
				t.Errorf("logged %q, want the retry noted: %v", logged, tc.logged)
			}
		})
	}
}

func TestCreateFreshGivesUpAfterItsAttempts(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	other := template(100, "kubehenge-k3s-build", tags, testPool)
	offered := slices.Repeat([]int{100}, createAttempts+1)
	f := &fakeCluster{t: t, views: [][]map[string]any{{other}}, configs: configsOf(other), nextIDs: offered}
	client := f.client()
	ctx := t.Context()
	cluster, err := client.Cluster(ctx)
	if err != nil {
		t.Fatal(err)
	}
	node, err := client.Node(ctx, "pve1")
	if err != nil {
		t.Fatal(err)
	}
	b := &Builder{Client: client, Storage: "local-lvm", Pool: testPool}
	_, err = b.createFresh(ctx, cluster, node, &tmpl, "local:import/image.qcow2", DefaultHardware(DefaultCPUType), "https://example.test/image.qcow2", nil)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("createFresh gave %v; want Proxmox VE's refusal once every attempt found the VM ID taken", err)
	}
	if len(f.nextIDs) != 1 || len(f.created) != 0 {
		t.Errorf("%d VM IDs left unasked, created %v; want %d attempts and nothing created", len(f.nextIDs), f.created, createAttempts)
	}
}

func TestWaitSelectableWaitsForTheViewToSettle(t *testing.T) {
	t.Parallel()
	tmpl, tags := rke2(t)
	converted := template(101, tmpl.Name, tags, testPool)
	stale := shownAs(converted, tmpl.Name, 0)
	// Long against the poll, so that only a view showing the template throughout can last it. Both
	// run on synctest's clock: on the real one, a test machine stalling for the settle window
	// between two answers would rightly count as a view that showed the template throughout.
	const settle = 200 * time.Millisecond
	newBuilder := func(f *fakeCluster) *Builder {
		return &Builder{Client: f.memoryClient(), Pool: testPool, selectableSettle: settle, selectablePoll: time.Millisecond}
	}

	t.Run("drops out once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := &fakeCluster{t: t, views: [][]map[string]any{{stale}, {converted}, {stale}, {converted}}, configs: configsOf(converted)}
			if err := newBuilder(f).waitSelectable(t.Context(), &tmpl, 101); err != nil {
				t.Fatal(err)
			}
			const lastDrop = 2
			served := f.servedAt()
			if len(served) <= lastDrop+1 {
				t.Fatalf("waitSelectable read the view %d times, returning before it showed the template again", len(served))
			}
			if shown := time.Since(served[lastDrop+1]); shown < settle {
				t.Errorf("waitSelectable returned %s after the template showed again, before the %s settle window", shown, settle)
			}
		})
	})

	t.Run("keeps flapping", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// More answers than the polls that fit in the context's time, each third without the
			// template.
			views := make([][]map[string]any, 2000)
			for i := range views {
				views[i] = []map[string]any{converted}
				if i%3 == 2 {
					views[i] = []map[string]any{stale}
				}
			}
			f := &fakeCluster{t: t, views: views, configs: configsOf(converted)}
			ctx, cancel := context.WithTimeout(t.Context(), 3*settle)
			defer cancel()
			if err := newBuilder(f).waitSelectable(ctx, &tmpl, 101); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("waitSelectable gave %v over a flapping view; want it still waiting", err)
			}
		})
	})

	t.Run("a second template", func(t *testing.T) {
		t.Parallel()
		second := template(102, tmpl.Name, tags, testPool)
		f := &fakeCluster{t: t, views: [][]map[string]any{{converted, second}}, configs: configsOf(converted, second)}
		if err := newBuilder(f).waitSelectable(t.Context(), &tmpl, 101); err == nil || !strings.Contains(err.Error(), "2 templates carry") {
			t.Errorf("waitSelectable gave %v; want the two templates refused", err)
		}
	})

	t.Run("a pool the caller may not audit", func(t *testing.T) {
		t.Parallel()
		// Proxmox VE's resource view leaves out the pool of a VM in a pool the caller lacks
		// Pool.Audit on.
		hidden := template(101, tmpl.Name, tags, "")
		f := &fakeCluster{t: t, views: [][]map[string]any{{hidden}}, configs: configsOf(hidden)}
		if err := newBuilder(f).waitSelectable(t.Context(), &tmpl, 101); err == nil || !strings.Contains(err.Error(), "Pool.Audit on /pool/"+testPool) {
			t.Errorf("waitSelectable gave %v; want the missing Pool.Audit named at once", err)
		}
	})
}
