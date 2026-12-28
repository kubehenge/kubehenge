package provisioner

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/csiproxy"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestParseVolumeHandle(t *testing.T) {
	t.Parallel()
	for handle, want := range map[string]volume{
		"zone-a/pve-2/local/102/vm-102-pvc-a900c737.raw": {node: "pve-2", storage: "local", volid: "local:102/vm-102-pvc-a900c737.raw", owner: 102},
		"region/pve-1/local-lvm/vm-4242-pvc-1234":        {node: "pve-1", storage: "local-lvm", volid: "local-lvm:vm-4242-pvc-1234", owner: 4242},
		"region//shared/101/vm-101-pvc-1.raw":            {storage: "shared", volid: "shared:101/vm-101-pvc-1.raw", owner: 101},
	} {
		got, err := parseVolumeHandle(handle)
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v; want %+v", handle, got, err, want)
		}
	}
	for _, bad := range []string{"", "a/b/c", "a/b/local/base-100-disk-0", "a/b/local/vm-x-disk"} {
		if _, err := parseVolumeHandle(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestReleased(t *testing.T) {
	t.Parallel()
	pv := &corev1.PersistentVolume{
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
			PersistentVolumeSource:        corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: csiDriver}},
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeReleased},
	}
	if !released(pv) {
		t.Error("a released volume of the plugin is not reclaimed")
	}
	pv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
	if released(pv) {
		t.Error("a retained volume is reclaimed")
	}
	pv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimDelete
	pv.Status.Phase = corev1.VolumeBound
	if released(pv) {
		t.Error("a bound volume is reclaimed")
	}
}

// fakePVE is a Proxmox VE cluster of nodes a and b holding cluster web's volume owner VM 4242, with
// node-local storage "local" and shared storage "ceph". Like Proxmox VE, it deletes an unused disk
// on the node its VM is on, and migration copies a VM's unused disks along.
type fakePVE struct {
	mu      sync.Mutex
	at      string
	offline map[string]bool
	config  map[string]string
	// volumes maps node/storage to the volumes there. Shared storage is under */ceph.
	volumes   map[string][]string
	moves     []string
	writes    int
	acl       []map[string]any
	aclWrites int
	destroyed bool
	// unlisted leaves the VM out of pool and resource listings, as for seconds after creating it.
	unlisted bool
	pool     string
	// token is whether the cluster user's token exists. tokens counts those created.
	token  bool
	tokens int
	// hang keeps every task running.
	hang bool
	// requests are those answered, as "<method> <path>".
	requests []string
	// clusterName, when set, is what /cluster/status names the Proxmox VE cluster.
	clusterName string
	// nextIDs are what /cluster/nextid offers, in turn. taken are VMIDs other VMs hold. Creating
	// VM 4242 makes it the volume owner.
	nextIDs []int
	taken   map[int]bool
	// unstarted are VMIDs whose create task Proxmox VE kills before it runs. The VM stays, locked.
	unstarted map[int]bool
	// userMissing has the cluster's user not exist yet. groups are those it is in, and userWrites
	// the bodies of its creation and changes.
	userMissing bool
	// userInfo is added to the user's record, as enable, expire and comment.
	userInfo map[string]any
	// tokenInfo is added to the cluster token's record. otherTokens are the user's other tokens.
	tokenInfo   map[string]any
	otherTokens []string
	groups      []string
	userWrites  []map[string]any
	// password is the cluster user's, which signs it in. tokenCreator is who created its token: the
	// user itself, or the controller. Like Proxmox VE from libpve-access-control 9.2.1, the fake
	// refuses the controller a token without privilege separation for another user, as it lacks
	// Permissions.Modify on /.
	password     string
	tokenCreator string
	// accounts sign in through the fake, and srv serves it, as serve sets them.
	accounts *pve.Accounts
	srv      *httptest.Server
	// storageList, when set, replaces the cluster's storages. inactive are "<node>/<storage>" pairs
	// that a node reports as not active, or disabled.
	storageList []map[string]any
	inactive    map[string]bool
	// destroys counts the destroys that were allowed, and protections the writes of the flag.
	destroys    int
	protections []string
	// poolPuts are the bodies of the writes that put a VM into a pool.
	poolPuts []string
	// vmidQuery is the vmid of the request being answered.
	vmidQuery string
	// members, when set, is the cluster's own node list. broken is a node whose VM paths answer
	// with brokenCode.
	members    []string
	broken     string
	brokenCode int
}

func newFakePVE(at string, volumes map[string][]string) *fakePVE {
	return &fakePVE{at: at, offline: map[string]bool{}, config: map[string]string{"name": webNames.VolumeOwner}, volumes: volumes, pool: webNames.Pool, inactive: map[string]bool{}}
}

// webNames are the names of the cluster team-a/web, whose volume owner the fake holds.
var webNames, _ = NamesFor("kubehenge", "team-a", "web")

func (f *fakePVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := answer{w}
	body := requestBody(r)
	path := strings.Split(strings.TrimPrefix(r.URL.Path, "/api2/json/"), "/")
	f.requests = append(f.requests, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api2/json"))
	f.vmidQuery = r.URL.Query().Get("vmid")
	switch {
	case f.clusterNodes(a, r, path):
	case f.creation(a, r, path, body):
	case r.URL.Path == "/api2/json/cluster/resources":
		f.resources(a)
	case r.URL.Path == "/api2/json/storage":
		a.reply(f.storages())
	case f.nodeStorageRoutes(a, path):
	case r.URL.Path == "/api2/json/nodes":
		a.reply(f.nodes())
	case len(path) == 3 && path[0] == "nodes" && path[2] == "status":
		a.reply(map[string]any{"memory": map[string]any{"free": 1 << 34}})
	case r.URL.Path == "/api2/json/pools":
		f.pools(a, r, body)
	case r.URL.Path == "/api2/json/access/acl" && r.Method == http.MethodPut:
		f.writeACL(body)
		a.reply(nil)
	case r.URL.Path == "/api2/json/access/acl":
		a.reply(f.acl)
	case len(path) >= 4 && path[0] == "access" && path[3] == "token":
		f.tokenRequest(a, r, path[2], body)
	case r.URL.Path == "/api2/json/access/users" && r.Method == http.MethodPost,
		len(path) == 3 && path[0] == "access" && path[1] == "users":
		f.user(a, r.Method, body)
	case path[0] == "access":
		a.reply(nil)
	case len(path) >= 4 && path[2] == "tasks" && f.hang:
		a.reply(map[string]any{"status": "running"})
	case len(path) >= 4 && path[2] == "tasks":
		a.reply(map[string]any{"status": "stopped", "exitstatus": "OK"})
	case len(path) >= 4 && path[2] == "qemu" && path[3] == "4242":
		f.vm(a, r.Method, path, body)
	default:
		http.NotFound(w, r)
	}
}

// requestBody is a request's form or JSON body: go-proxmox sends JSON, a sign-in a form.
func requestBody(r *http.Request) map[string]any {
	body := map[string]any{}
	if r.Body == nil {
		return body
	}
	raw, _ := io.ReadAll(r.Body)
	if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		_ = json.Unmarshal(raw, &body)
		return body
	}
	form, _ := url.ParseQuery(string(raw))
	for k := range form {
		body[k] = form.Get(k)
	}
	return body
}

// nodeStorageRoutes answers a node's list of storages and the content of one. It reports whether
// it answered.
func (f *fakePVE) nodeStorageRoutes(a answer, path []string) bool {
	switch {
	case len(path) == 3 && path[0] == "nodes" && path[2] == "storage":
		a.reply(f.nodeStorages(path[1]))
	case len(path) == 5 && path[2] == "storage" && path[4] == "content" && f.inactive[path[1]+"/"+path[3]]:
		a.fail("storage '" + path[3] + "' is not online")
	case len(path) == 5 && path[2] == "storage" && path[4] == "content":
		a.reply(f.content(path[1]+"/"+path[3], f.vmidQuery))
	default:
		return false
	}
	return true
}

func (f *fakePVE) storages() []map[string]any {
	if f.storageList != nil {
		return f.storageList
	}
	return []map[string]any{
		{"storage": "local", "content": "images,iso", "shared": 0},
		{"storage": "ceph", "content": "images", "shared": 1},
	}
}

// nodeStorages answers /nodes/{node}/storage: every storage the node may have, active and enabled
// unless marked inactive.
func (f *fakePVE) nodeStorages(node string) []map[string]any {
	var list []map[string]any
	for _, s := range f.storages() {
		name := fmt.Sprint(s["storage"])
		if nodes, restricted := s["nodes"].(string); restricted && !slices.Contains(splitList(nodes), node) {
			continue
		}
		entry := map[string]any{"storage": name, "active": 1, "enabled": 1}
		if f.inactive[node+"/"+name] {
			entry = map[string]any{"storage": name, "active": 0, "enabled": 1}
		}
		list = append(list, entry)
	}
	return list
}

// user answers for the cluster's user as Proxmox VE does: a change replaces its groups unless told
// to append.
func (f *fakePVE) user(a answer, method string, body map[string]any) {
	switch method {
	case http.MethodGet:
		if f.userMissing {
			a.fail("no such user")
			return
		}
		info := map[string]any{"groups": f.groups}
		maps.Copy(info, f.userInfo)
		a.reply(info)
	case http.MethodDelete:
		f.userMissing, f.groups, f.token, f.password = true, nil, false, ""
		f.acl = slices.DeleteFunc(f.acl, func(e map[string]any) bool { return e["ugid"] == webNames.User })
		a.reply(nil)
	case http.MethodPost, http.MethodPut:
		if method == http.MethodPost && !f.userMissing {
			a.fail("create user failed: user '" + webNames.User + "' already exists")
			return
		}
		f.userWrites = append(f.userWrites, body)
		f.userMissing = false
		if password, ok := body["password"].(string); ok {
			f.password = password
		}
		if body["append"] == nil {
			f.groups = nil
		}
		groups, ok := body["groups"].(string)
		if !ok {
			a.fail("groups: not a list")
			return
		}
		f.groups = append(f.groups, splitList(groups)...)
		a.reply(nil)
	default:
		a.reply(nil)
	}
}

// clusterNodes answers the cluster's node list and a broken node's VM paths, where set. It reports
// whether it answered.
func (f *fakePVE) clusterNodes(a answer, r *http.Request, path []string) bool {
	switch {
	case r.URL.Path == "/api2/json/cluster/config/nodes" && f.members != nil:
		nodes := make([]map[string]any, 0, len(f.members))
		for _, m := range f.members {
			nodes = append(nodes, map[string]any{"node": m})
		}
		a.reply(nodes)
	case f.broken != "" && len(path) >= 3 && path[0] == "nodes" && path[1] == f.broken && path[2] == "qemu":
		a.failWith(f.brokenCode, "connection failed")
	default:
		return false
	}
	return true
}

func (f *fakePVE) resources(a answer) {
	if f.destroyed || f.unlisted {
		a.reply([]any{})
		return
	}
	a.reply([]map[string]any{{"vmid": 4242, "node": f.at, "pool": f.pool}})
}

func (f *fakePVE) nodes() []map[string]any {
	names := []string{"a", "b"}
	nodes := make([]map[string]any, 0, len(names))
	for _, n := range names {
		status := "online"
		if f.offline[n] {
			status = "offline"
		}
		nodes = append(nodes, map[string]any{"node": n, "status": status})
	}
	return nodes
}

func (f *fakePVE) pools(a answer, r *http.Request, body map[string]any) {
	if r.Method == http.MethodDelete {
		a.reply(nil)
		return
	}
	if r.Method == http.MethodPut {
		f.pool = fmt.Sprint(body["poolid"])
		f.poolPuts = append(f.poolPuts, fmt.Sprint(body))
		a.reply(nil)
		return
	}
	if f.destroyed || f.unlisted || r.URL.Query().Get("poolid") != f.pool {
		a.reply([]map[string]any{{"members": []any{}}})
		return
	}
	a.reply([]map[string]any{{"comment": poolComment, "members": []map[string]any{{"type": "qemu", "vmid": 4242, "name": webNames.VolumeOwner, "node": f.at}}}})
}

func (f *fakePVE) writeACL(body map[string]any) {
	f.aclWrites++
	entry := map[string]any{"path": body["path"], "type": "user", "ugid": body["users"], "roleid": body["roles"]}
	f.acl = slices.DeleteFunc(f.acl, func(e map[string]any) bool {
		return e["path"] == entry["path"] && e["ugid"] == entry["ugid"] && e["roleid"] == entry["roleid"]
	})
	if body["delete"] == nil {
		entry["propagate"] = body["propagate"]
		f.acl = append(f.acl, entry)
	}
}

// fakeTicket is the ticket the fake signs the cluster's user in with.
const fakeTicket = "PVE:fake-ticket"

// ticket signs the cluster's user in with its password.
func (f *fakePVE) ticket(a answer, body map[string]any) {
	if f.password == "" || body["username"] != webNames.User || body["password"] != f.password {
		a.failWith(http.StatusUnauthorized, "authentication failure")
		return
	}
	a.reply(map[string]any{"username": webNames.User, "ticket": fakeTicket, "CSRFPreventionToken": "csrf"})
}

func (f *fakePVE) tokenRequest(a answer, r *http.Request, user string, body map[string]any) {
	switch r.Method {
	case http.MethodPost:
		creator := "controller"
		if r.Header.Get("Cookie") == "PVEAuthCookie="+fakeTicket && r.Header.Get("Csrfpreventiontoken") == "csrf" {
			creator = user
		}
		if privsep := fmt.Sprint(body["privsep"]); (privsep == "0" || privsep == "false") && creator != user {
			a.refuse("Permission check failed (/, Permissions.Modify)")
			return
		}
		f.token, f.tokenCreator = true, creator
		f.tokens++
		a.reply(map[string]any{"value": fmt.Sprintf("secret-%d", f.tokens)})
	case http.MethodDelete:
		f.token = false
		a.reply(nil)
	default:
		if strings.HasSuffix(r.URL.Path, "/token") {
			list := make([]map[string]any, 0, 1+len(f.otherTokens))
			list = append(list, map[string]any{"tokenid": webNames.Token})
			for _, id := range f.otherTokens {
				list = append(list, map[string]any{"tokenid": id})
			}
			a.reply(list)
			return
		}
		if !f.token {
			a.fail("no such token 'cluster' for user '" + user + "'")
			return
		}
		a.reply(maps.Clone(f.tokenInfo))
	}
}

func (f *fakePVE) content(storage, vmid string) []map[string]any {
	var content []map[string]any
	for _, v := range f.volumes[storage] {
		if strings.Contains(v, "vm-"+vmid+"-") {
			content = append(content, map[string]any{"volid": v})
		}
	}
	return content
}

// creation answers what creating a cluster's objects reads beyond its own VM: the cluster's status,
// the user's sign-in, the next free VMID and the create itself. It reports whether it answered.
func (f *fakePVE) creation(a answer, r *http.Request, path []string, body map[string]any) bool {
	switch {
	case r.URL.Path == "/api2/json/access/ticket" && r.Method == http.MethodPost:
		f.ticket(a, body)
	case r.URL.Path == "/api2/json/cluster/status" && f.clusterName != "":
		a.reply([]map[string]any{{"type": "cluster", "name": f.clusterName}})
	case r.URL.Path == "/api2/json/cluster/nextid" && len(f.nextIDs) > 0:
		a.reply(strconv.Itoa(f.nextIDs[0]))
		f.nextIDs = f.nextIDs[1:]
	case len(path) == 3 && path[0] == "nodes" && path[2] == "qemu" && r.Method == http.MethodPost:
		f.create(a, path[1], body)
	default:
		return false
	}
	return true
}

// create creates a VM on node: VM 4242 becomes the volume owner, and a taken VMID is refused as
// Proxmox VE refuses it.
func (f *fakePVE) create(a answer, node string, body map[string]any) {
	id, ok := body["vmid"].(float64)
	if !ok {
		a.fail("no vmid")
		return
	}
	vmid := int(id)
	switch {
	case f.unstarted[vmid]:
		f.taken[vmid] = true
		a.fail("got no worker upid - start worker failed")
	case f.taken[vmid]:
		a.fail(fmt.Sprintf("unable to create VM %d - VM %d already exists on node '%s'", vmid, vmid, node))
	case vmid == 4242:
		f.destroyed, f.at = false, node
		f.config = map[string]string{"name": fmt.Sprint(body["name"])}
		f.pool = fmt.Sprint(body["pool"])
		a.reply("UPID:create")
	default:
		a.fail(fmt.Sprintf("creating VM %d is not modelled", vmid))
	}
}

// vm answers for the volume owner VM.
func (f *fakePVE) vm(a answer, method string, path []string, body map[string]any) {
	if f.destroyed || path[1] != f.at {
		a.fail("Configuration file 'nodes/" + path[1] + "/qemu-server/4242.conf' does not exist")
		return
	}
	switch {
	case len(path) == 4 && method == http.MethodDelete:
		if f.config["protection"] == "1" {
			a.fail("can't remove VM 4242: protection is enabled")
			return
		}
		f.destroys++
		for key, vols := range f.volumes {
			if key == f.at+"/local" || key == "*/ceph" {
				f.volumes[key] = slices.DeleteFunc(vols, func(v string) bool { return strings.Contains(v, "vm-4242-") })
			}
		}
		f.destroyed = true
		a.reply("UPID:destroy")
	case len(path) == 5 && path[4] == "migrate":
		f.migrate(a, body)
	case method == http.MethodPut:
		f.writeConfig(a, body)
	default:
		a.reply(f.config)
	}
}

func (f *fakePVE) migrate(a answer, body map[string]any) {
	for k, v := range f.config {
		if strings.HasPrefix(k, "unused") && !strings.HasPrefix(v, "ceph:") {
			a.fail("copying local disk " + v + " is not modelled")
			return
		}
	}
	target, ok := body["target"].(string)
	if !ok {
		a.fail("no target node")
		return
	}
	f.moves = append(f.moves, f.at+"->"+target)
	f.at = target
	a.reply("UPID:migrate")
}

func (f *fakePVE) writeConfig(a answer, body map[string]any) {
	f.writes++
	if v, ok := body["protection"]; ok {
		f.protections = append(f.protections, fmt.Sprint(v))
	}
	if keys, ok := body["delete"].(string); ok {
		if f.config["protection"] == "1" {
			a.fail("can't remove unused disk: protection is enabled")
			return
		}
		for k := range strings.SplitSeq(keys, ",") {
			if !f.free(f.at, f.config[k]) {
				a.fail("no such volume '" + f.config[k] + "' on node " + f.at)
				return
			}
			delete(f.config, k)
		}
	}
	for k, v := range body {
		if k != "delete" {
			f.config[k] = fmt.Sprint(v)
		}
	}
	a.reply(nil)
}

func (f *fakePVE) free(node, volid string) bool {
	storage, _, ok := strings.Cut(volid, ":")
	if !ok {
		return false
	}
	key := node + "/" + storage
	if storage == "ceph" {
		key = "*/ceph"
	}
	i := slices.Index(f.volumes[key], volid)
	if i < 0 {
		return false
	}
	f.volumes[key] = slices.Delete(f.volumes[key], i, i+1)
	return true
}

// answer replies as Proxmox VE does.
type answer struct{ w http.ResponseWriter }

func (a answer) reply(data any) {
	if err := json.NewEncoder(a.w).Encode(map[string]any{"data": data}); err != nil {
		panic(err)
	}
}

// fail gives the reason for a failure in the status line, the only part go-proxmox reads.
func (a answer) fail(msg string) { a.failWith(http.StatusInternalServerError, msg) }

// refuse is Proxmox VE's answer to a request its caller lacks the privileges for.
func (a answer) refuse(msg string) { a.failWith(http.StatusForbidden, msg) }

func (a answer) failWith(code int, msg string) {
	hijacker, ok := a.w.(http.Hijacker)
	if !ok {
		panic("the test server's connections cannot be taken over")
	}
	conn, buf, err := hijacker.Hijack()
	if err != nil {
		panic(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = fmt.Fprintf(buf, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", code, msg)
	_ = buf.Flush()
}

// moved records owner VM moves through the controller's token.
type moved struct{ pve *proxmox.Client }

func (m moved) MoveVolumeOwner(ctx context.Context, vmid int, from, to string) error {
	p := &Proxmox{Client: m.pve}
	return p.MoveVolumeOwner(ctx, vmid, from, to)
}

func (m moved) Protect(ctx context.Context, node string, vmid int) error {
	p := &Proxmox{Client: m.pve}
	return p.Protect(ctx, node, vmid)
}

func (m moved) Unprotect(ctx context.Context, node string, vmid int) error {
	p := &Proxmox{Client: m.pve}
	return p.Unprotect(ctx, node, vmid)
}

func serve(t *testing.T, f *fakePVE) *proxmox.Client {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	accounts, err := pve.NewAccounts(pve.Config{URL: srv.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	f.accounts, f.srv = accounts, srv
	return proxmox.NewClient(srv.URL+"/api2/json", proxmox.WithHTTPClient(srv.Client()))
}

// roundTripper is a transport made of a function.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// tokenReadsAnswered has answer reply to the cluster client's reads of the token in place of the
// fake, through the checks pve.Connect's client makes.
func tokenReadsAnswered(f *fakePVE, p *Proxmox, answer func(*http.Request) (*http.Response, error)) {
	next := f.srv.Client().Transport
	p.Client = proxmox.NewClient(f.srv.URL+"/api2/json", proxmox.WithHTTPClient(&http.Client{Transport: pve.CheckStatus(roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/token/") {
			return answer(r)
		}
		return next.RoundTrip(r)
	}))}))
}

// serveCloud is a Proxmox on the fake, which signs in as the cluster's user through the fake too.
func serveCloud(t *testing.T, f *fakePVE) *Proxmox {
	t.Helper()
	c := serve(t, f)
	return &Proxmox{Client: c, Accounts: f.accounts}
}

// withSettings gives p the settings.
func withSettings(p *Proxmox, s *Settings) *Proxmox {
	p.Settings = *s
	return p
}

// cloudSettings are those of a cluster in the clusters' group, with the region given.
var cloudSettings = Settings{Group: "kubehenge-clusters", Role: "kubehenge-cluster", Region: "lab"}

func TestVolumeOwnerDescribedOnlyWhenItDiffers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakePVE("a", nil)
	p := serveCloud(t, f)
	n := webNames
	describe := func() {
		t.Helper()
		found, err := p.isVolumeOwner(ctx, n, 4242, "a", nil)
		if err != nil || !found.ours {
			t.Fatalf("ours = %v, %v", found.ours, err)
		}
		if err := p.describeVolumeOwner(ctx, "a", 4242, n, found.config); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		describe()
	}
	if f.writes != 1 || f.config["tags"] != "kubehenge;volumes" || !strings.Contains(f.config["description"], "kubehenge/team-a.web") {
		t.Fatalf("%d writes, config %v", f.writes, f.config)
	}
	f.config["description"] = "changed by hand"
	describe()
	if f.writes != 2 || !strings.Contains(f.config["description"], "kubehenge/team-a.web") {
		t.Errorf("a changed description was not put back: %d writes, config %v", f.writes, f.config)
	}
}

func TestGrantWrittenOnlyWhenItDiffers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakePVE("a", nil)
	p := withSettings(serveCloud(t, f), &Settings{Role: "kubehenge-cluster-vms"})
	n := Names{Pool: "kubehenge/team-a.web", User: "kubehenge.team-a.web@pve"}
	// Another user's grant on the same pool stays as it is.
	f.acl = []map[string]any{{"path": "/pool/kubehenge/team-a.web", "type": "user", "ugid": "admin@pve", "roleid": "Administrator", "propagate": 1}}
	for range 3 {
		if err := p.ensureGrant(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]any{"path": "/pool/kubehenge/team-a.web", "type": "user", "ugid": n.User, "roleid": "kubehenge-cluster-vms", "propagate": float64(1)}
	if f.aclWrites != 1 || len(f.acl) != 2 || !maps.Equal(f.acl[1], want) {
		t.Fatalf("%d writes, ACL %v", f.aclWrites, f.acl)
	}

	p.Settings.Role = "kubehenge-cluster-vms-v2"
	if err := p.ensureGrant(ctx, n); err != nil {
		t.Fatal(err)
	}
	if len(f.acl) != 2 || f.acl[0]["ugid"] != "admin@pve" || f.acl[1]["roleid"] != "kubehenge-cluster-vms-v2" {
		t.Errorf("after a role change the ACL is %v", f.acl)
	}
}

func TestDeleteThroughOwner(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{"a/local": {"local:4242/vm-4242-other.raw", "local:4242/vm-4242-pvc-1.raw"}})
	f.config["unused0"] = "local:4242/vm-4242-other.raw"
	api := serve(t, f)

	if err := deleteThroughOwner(context.Background(), api, "a", 4242, "local:4242/vm-4242-pvc-1.raw"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.volumes["a/local"], []string{"local:4242/vm-4242-other.raw"}) {
		t.Errorf("volumes left %v", f.volumes)
	}
	if f.config["unused0"] != "local:4242/vm-4242-other.raw" {
		t.Errorf("an unrelated unused disk was touched: %v", f.config)
	}
}

func TestDeleteVolumeMovesTheOwnerToANodeLocalVolume(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{"b/local": {"local:4242/vm-4242-pvc-1.raw"}})
	api := serve(t, f)
	o := &ownerVM{pve: api, mover: moved{api}, vmid: 4242, created: "a"}

	v, err := parseVolumeHandle("lab/b/local/4242/vm-4242-pvc-1.raw")
	if err != nil {
		t.Fatal(err)
	}
	if err := o.deleteVolume(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if len(f.volumes["b/local"]) != 0 || !slices.Equal(f.moves, []string{"a->b"}) {
		t.Errorf("volumes %v, moves %v", f.volumes, f.moves)
	}
}

func TestDeleteVolumeOnSharedStorageLeavesTheOwnerWhereItIs(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{"*/ceph": {"ceph:vm-4242-pvc-1"}})
	api := serve(t, f)
	o := &ownerVM{pve: api, vmid: 4242, created: "a"}

	if err := o.deleteVolume(context.Background(), volume{storage: "ceph", volid: "ceph:vm-4242-pvc-1", owner: 4242}); err != nil {
		t.Fatal(err)
	}
	if len(f.volumes["*/ceph"]) != 0 || len(f.moves) != 0 {
		t.Errorf("volumes %v, moves %v", f.volumes, f.moves)
	}
}

func TestOwnerWithUnusedDisksDoesNotMove(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{
		"a/local": {"local:4242/vm-4242-pvc-0.raw"},
		"b/local": {"local:4242/vm-4242-pvc-1.raw"},
	})
	f.config["unused0"] = "local:4242/vm-4242-pvc-0.raw"
	api := serve(t, f)
	o := &ownerVM{pve: api, mover: moved{api}, vmid: 4242, created: "a"}

	if err := o.deleteVolume(context.Background(), volume{node: "b", storage: "local", volid: "local:4242/vm-4242-pvc-1.raw", owner: 4242}); err == nil {
		t.Fatal("moved an owner VM with an unused disk")
	}
	if len(f.moves) != 0 || len(f.volumes["a/local"]) != 1 {
		t.Errorf("volumes %v, moves %v", f.volumes, f.moves)
	}
	// The half-done deletion finishes when its own volume comes round, and the move follows.
	if err := o.deleteVolume(context.Background(), volume{node: "a", storage: "local", volid: "local:4242/vm-4242-pvc-0.raw", owner: 4242}); err != nil {
		t.Fatal(err)
	}
	if err := o.deleteVolume(context.Background(), volume{node: "b", storage: "local", volid: "local:4242/vm-4242-pvc-1.raw", owner: 4242}); err != nil {
		t.Fatal(err)
	}
	if len(f.volumes["a/local"])+len(f.volumes["b/local"]) != 0 {
		t.Errorf("volumes left %v", f.volumes)
	}
}

func TestRemoveDeletesVolumesOnEveryNode(t *testing.T) {
	t.Parallel()
	// The owner VM has moved to b since its creation on a, and a deletion there stopped half-way.
	f := newFakePVE("b", map[string][]string{
		"a/local": {"local:4242/vm-4242-pvc-0.raw", "local:100/vm-100-disk-0.raw"},
		"b/local": {"local:4242/vm-4242-pvc-1.raw", "local:4242/vm-4242-pvc-2.raw"},
		"*/ceph":  {"ceph:vm-4242-pvc-3"},
	})
	f.config["unused0"] = "local:4242/vm-4242-pvc-2.raw"
	p := serveCloud(t, f)
	n, err := NamesFor("kubehenge", "team-a", "web")
	if err != nil {
		t.Fatal(err)
	}

	// The owner's unused disk names local, the cluster's storage variable ceph.
	if _, err := p.Remove(context.Background(), n, Credentials{}, []string{"ceph"}, false); err != nil {
		t.Fatal(err)
	}
	if !f.destroyed {
		t.Error("the owner VM is still there")
	}
	for key, vols := range f.volumes {
		for _, v := range vols {
			if strings.Contains(v, "vm-4242-") {
				t.Errorf("volume %s left on %s", v, key)
			}
		}
	}
	if !slices.Equal(f.volumes["a/local"], []string{"local:100/vm-100-disk-0.raw"}) {
		t.Errorf("another VM's volume was touched: %v", f.volumes["a/local"])
	}
}

func TestRemoveWaitsForAnOfflineNode(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{"b/local": {"local:4242/vm-4242-pvc-1.raw"}})
	f.offline["b"] = true
	p := serveCloud(t, f)
	n, err := NamesFor("kubehenge", "team-a", "web")
	if err != nil {
		t.Fatal(err)
	}

	_, err = p.Remove(context.Background(), n, Credentials{}, []string{"local"}, false)
	if err == nil || !strings.Contains(err.Error(), "node b is offline") || !strings.Contains(err.Error(), "storage local") {
		t.Fatalf("got %v; want a refusal naming node b and its storage local while it is offline", err)
	}
	if f.destroyed {
		t.Error("destroyed the owner VM, which would leave the offline node's volumes without one")
	}
}

func TestRemoveWaitsForAnOwnerNotListedYet(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{"a/local": {"local:4242/vm-4242-pvc-1.raw"}})
	f.unlisted = true
	p := serveCloud(t, f)
	held := Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}

	if _, err := p.Remove(context.Background(), webNames, held, []string{"local"}, false); err == nil {
		t.Fatal("removed the cluster before its owner VM's pool was confirmed")
	}
	if f.destroyed {
		t.Fatal("destroyed an owner VM whose pool was not confirmed")
	}
	f.unlisted = false
	if _, err := p.Remove(context.Background(), webNames, held, []string{"local"}, false); err != nil {
		t.Fatal(err)
	}
	if !f.destroyed {
		t.Error("the owner VM was left behind")
	}
}

func TestReclaimLeavesAnAttachedVolume(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{"a/local": {"local:4242/vm-4242-pvc-1.raw", "local:4242/vm-4242-pvc-2.raw"}})
	api := serve(t, f)
	released := func(name string) *corev1.PersistentVolume {
		return &corev1.PersistentVolume{
			Name: name,
			Spec: corev1.PersistentVolumeSpec{
				PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
				PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
					Driver: csiDriver, VolumeHandle: "lab/a/local/4242/vm-4242-" + name + ".raw",
				}},
			},
			Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeReleased},
		}
	}
	pv1 := "pvc-1"
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, storagev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	// pvc-3 was restored from a snapshot: its volume is a copy on a holder VM, which the CSI proxy
	// deletes when the plugin asks. The fake has no volume of that name, so deleting it through the
	// owner VM would fail the reclaim.
	restored := &corev1.ConfigMap{
		Namespace: csiproxy.Namespace, Name: "copy-3", Labels: map[string]string{csiproxy.CopyLabel: ""},
		Data: map[string]string{
			"storage": "local", "volume": "4242/vm-4242-pvc-3.raw", "source": "local:4243/vm-4243-disk-0.raw",
			"node": "a", "holder": "4243", "slot": "scsi0", "state": "done", "copy": "local:4243/vm-4243-disk-1.raw",
		},
	}
	workload := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		released("pvc-1"), released("pvc-2"), released("pvc-3"), restored,
		&storagev1.VolumeAttachment{
			Name: "csi-1",
			Spec: storagev1.VolumeAttachmentSpec{Attacher: csiDriver, NodeName: "gone", Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: &pv1}},
		},
	).Build()
	r := &Reclaimer{Connect: func(string) (*proxmox.Client, error) { return api, nil }}

	creds := Credentials{TokenID: webNames.TokenID(), TokenSecret: "s3cret", VolumeOwner: 4242, VolumeOwnerNode: "a"}
	if err := r.reclaimIn(context.Background(), cluster(), creds, workload); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.volumes["a/local"], []string{"local:4242/vm-4242-pvc-1.raw"}) {
		t.Errorf("volumes left %v; want only the attached one", f.volumes["a/local"])
	}
}

func TestHangingTaskIsGivenUpOn(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.hang = true
	p := serveCloud(t, f)
	err := p.waitTask(context.Background(), "a", "UPID:a:destroy", 250*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "still running after") {
		t.Fatalf("got %v", err)
	}
}

// Every cluster is reconciled again every few minutes. Once its objects are there, that reads only
// what is the cluster's own: no listing of every VM or user, and the region once.
func TestSteadyReconcileReadsOnlyTheClustersOwn(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.token, f.clusterName = true, "lab"
	f.acl = []map[string]any{{"path": "/pool/" + webNames.Pool, "type": "user", "ugid": webNames.User, "roleid": "kubehenge-cluster", "propagate": 1}}
	p := serveCloud(t, f)
	p.Settings = Settings{Role: "kubehenge-cluster"}
	held := Credentials{TokenID: webNames.TokenID(), TokenSecret: "s3cret", VolumeOwner: 4242, VolumeOwnerNode: "a"}
	record := func(Credentials) error { return nil }
	if _, err := p.Ensure(context.Background(), webNames, Access{}, held, record); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.requests = nil
	f.mu.Unlock()
	c, err := p.Ensure(context.Background(), webNames, Access{}, held, record)
	if err != nil || c.Region != "lab" || c.VolumeOwner != 4242 {
		t.Fatalf("Ensure = %+v, %v", c, err)
	}
	want := []string{
		"GET /pools",
		"GET /access/users/" + webNames.User,
		"GET /access/users/" + webNames.User + "/token/" + webNames.Token,
		"GET /access/acl",
		"GET /nodes/a/qemu/4242/config",
	}
	if !slices.Equal(f.requests, want) {
		t.Fatalf("asked\n%s\nwant\n%s", strings.Join(f.requests, "\n"), strings.Join(want, "\n"))
	}
}

// A host that joins a cluster later is named after the cluster. The clusters made before keep the
// region they were given, unless --region says otherwise.
func TestRecordedRegionSurvivesTheHostJoiningACluster(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, setting, want string }{
		{"kept", "", "pve1"},
		{"override", "zone", "zone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakePVE("a", nil)
			f.token, f.clusterName = true, "lab"
			f.acl = []map[string]any{{"path": "/pool/" + webNames.Pool, "type": "user", "ugid": webNames.User, "roleid": "kubehenge-cluster", "propagate": 1}}
			p := &Proxmox{Client: serve(t, f), Settings: Settings{Role: "kubehenge-cluster", Region: tc.setting}}
			held := Credentials{TokenID: webNames.TokenID(), TokenSecret: "s3cret", VolumeOwner: 4242, VolumeOwnerNode: "a", Region: "pve1"}
			c, err := p.Ensure(context.Background(), webNames, Access{}, held, func(Credentials) error { return nil })
			if err != nil || c.Region != tc.want {
				t.Fatalf("Ensure = %+v, %v; want region %s", c, err, tc.want)
			}
		})
	}
}

func TestVolumeOwnerTakesAnotherVMIDWhenTheOfferedOneIsTaken(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	// No owner yet. VM 100 is created by something else between nextid and the create.
	f.destroyed, f.token, f.clusterName = true, true, "lab"
	f.nextIDs, f.taken = []int{100, 4242}, map[int]bool{100: true}
	p := withSettings(serveCloud(t, f), &Settings{Role: "kubehenge-cluster"})
	var recorded []int
	record := func(c Credentials) error { recorded = append(recorded, c.VolumeOwner); return nil }
	c, err := p.Ensure(context.Background(), webNames, Access{}, Credentials{TokenID: webNames.TokenID(), TokenSecret: "s3cret"}, record)
	if err != nil || c.VolumeOwner != 4242 || c.VolumeOwnerNode != "a" {
		t.Fatalf("Ensure = %+v, %v; want volume owner 4242 on a", c, err)
	}
	if !slices.Equal(recorded, []int{100, 4242}) {
		t.Errorf("recorded volume owners %v; want 100, then 4242 once 100 was taken", recorded)
	}
	if f.destroyed || f.config["name"] != webNames.VolumeOwner {
		t.Errorf("volume owner VM 4242 is %v, destroyed %v", f.config, f.destroyed)
	}
}

// A create whose task Proxmox VE killed before it ran leaves its VMID locked. The owner is created
// under the next VMID.
func TestVolumeOwnerTakesAnotherVMIDWhenItsCreateNeverStarted(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.destroyed, f.token, f.clusterName = true, true, "lab"
	f.nextIDs, f.taken, f.unstarted = []int{100, 4242}, map[int]bool{}, map[int]bool{100: true}
	p := withSettings(serveCloud(t, f), &Settings{Role: "kubehenge-cluster"})
	var recorded []int
	record := func(c Credentials) error { recorded = append(recorded, c.VolumeOwner); return nil }
	c, err := p.Ensure(context.Background(), webNames, Access{}, Credentials{TokenID: webNames.TokenID(), TokenSecret: "s3cret"}, record)
	if err != nil || c.VolumeOwner != 4242 || c.VolumeOwnerNode != "a" {
		t.Fatalf("Ensure = %+v, %v; want volume owner 4242 on a", c, err)
	}
	if !slices.Equal(recorded, []int{100, 4242}) {
		t.Errorf("recorded volume owners %v; want 100, then 4242 once 100 never started", recorded)
	}
}

func TestVolumeOwnerGivesUpAfterItsAttempts(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.destroyed, f.token, f.clusterName = true, true, "lab"
	f.nextIDs, f.taken = slices.Repeat([]int{100}, volumeOwnerAttempts+1), map[int]bool{100: true}
	p := withSettings(serveCloud(t, f), &Settings{Role: "kubehenge-cluster"})
	_, err := p.Ensure(context.Background(), webNames, Access{}, Credentials{TokenID: webNames.TokenID(), TokenSecret: "s3cret"}, func(Credentials) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("Ensure gave %v; want Proxmox VE's refusal once every attempt found the VMID taken", err)
	}
	if len(f.nextIDs) != 1 {
		t.Errorf("%d VMIDs left unasked; want %d attempts", len(f.nextIDs), volumeOwnerAttempts)
	}
}

func TestNewTokenKeptBeforeALaterFailure(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	// No /cluster/status in the fake: reading the region fails after the token is created.
	p := serveCloud(t, f)
	var recorded Credentials
	record := func(c Credentials) error { recorded = c; return nil }

	_, err := p.Ensure(context.Background(), webNames, Access{}, Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}, record)
	if err == nil || !strings.Contains(err.Error(), "cluster status") {
		t.Fatalf("got %v, want a failure to read the cluster status", err)
	}
	if recorded.TokenSecret != "secret-1" || recorded.TokenID != webNames.TokenID() || recorded.VolumeOwner != 4242 {
		t.Fatalf("recorded %+v", recorded)
	}
	p.Settings.Region = "lab"
	if _, err := p.Ensure(context.Background(), webNames, Access{}, recorded, record); err != nil {
		t.Fatal(err)
	}
	if f.tokens != 1 {
		t.Errorf("%d tokens created; the kept secret was not used", f.tokens)
	}
}

// Proxmox VE refuses the controller a token without privilege separation for the cluster's user,
// as it lacks Permissions.Modify on /. The user signs in with a password nobody keeps and creates
// its token itself, and then gets its rights on the pool.
func TestClusterTokenMadeByItsOwnUser(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.userMissing = true
	p := serveCloud(t, f)
	p.Settings = cloudSettings
	var recorded Credentials
	c, err := p.Ensure(t.Context(), webNames, Access{}, Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}, func(c Credentials) error { recorded = c; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if f.tokenCreator != webNames.User || f.tokens != 1 {
		t.Errorf("token created by %q (%d tokens), want %s", f.tokenCreator, f.tokens, webNames.User)
	}
	if c.TokenSecret != "secret-1" || recorded.TokenSecret != "secret-1" || recorded.TokenID != webNames.TokenID() {
		t.Errorf("kept %+v, recorded %+v", c, recorded)
	}
	if password, ok := f.userWrites[0]["password"].(string); !ok || len(password) < 20 || strings.Contains(fmt.Sprintf("%+v", recorded), password) {
		t.Errorf("the user's password %q is too short or kept", password)
	}
	if !slices.ContainsFunc(f.acl, func(e map[string]any) bool { return e["path"] == "/pool/"+webNames.Pool && e["ugid"] == webNames.User }) {
		t.Errorf("the new user holds no role on its pool: %v", f.acl)
	}
}

// A token whose secret is lost cannot be made again by the controller, and only the user's
// creation knows its password, so the user is made again with a new token and its rights.
func TestTokenWithoutItsSecretReplacesTheUser(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.token, f.groups = true, []string{"kubehenge-clusters"}
	f.acl = []map[string]any{{"path": "/pool/" + webNames.Pool, "type": "user", "ugid": webNames.User, "roleid": "kubehenge-cluster", "propagate": 1}}
	p := serveCloud(t, f)
	p.Settings = cloudSettings
	held := Credentials{TokenID: webNames.TokenID(), VolumeOwner: 4242, VolumeOwnerNode: "a"}
	c, err := p.Ensure(t.Context(), webNames, Access{}, held, func(Credentials) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.requests, "DELETE /access/users/"+webNames.User) || c.TokenSecret != "secret-1" || f.tokenCreator != webNames.User {
		t.Fatalf("secret %q by %q after\n%s", c.TokenSecret, f.tokenCreator, strings.Join(f.requests, "\n"))
	}
	if !slices.Equal(f.groups, []string{"kubehenge-clusters"}) || len(f.acl) != 1 || f.acl[0]["ugid"] != webNames.User {
		t.Errorf("the new user is in %v and holds %v", f.groups, f.acl)
	}
}

// existingCluster is a fake holding the cluster's user, its token and its grant on the pool, and a
// Proxmox on it that knows the token's secret.
func existingCluster(t *testing.T) (*fakePVE, *Proxmox, Credentials) {
	t.Helper()
	f := newFakePVE("a", nil)
	f.token, f.groups = true, []string{"kubehenge-clusters"}
	f.acl = []map[string]any{{"path": "/pool/" + webNames.Pool, "type": "user", "ugid": webNames.User, "roleid": "kubehenge-cluster", "propagate": 1}}
	p := serveCloud(t, f)
	p.Settings = cloudSettings
	return f, p, Credentials{TokenID: webNames.TokenID(), TokenSecret: "s3cret", VolumeOwner: 4242, VolumeOwnerNode: "a"}
}

// Only Proxmox VE's own answer says the token is gone. A read that got none, as when the name
// lookup failed, fails the reconcile to retry it and deletes nothing.
func TestTokenReadWithoutAnAnswerDeletesNothing(t *testing.T) {
	t.Parallel()
	f, p, held := existingCluster(t)
	tokenReadsAnswered(f, p, func(*http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "pve", IsNotFound: true}
	})
	if _, err := p.Ensure(t.Context(), webNames, Access{}, held, func(Credentials) error { return nil }); err == nil || !strings.Contains(err.Error(), "reading token") {
		t.Fatalf("Ensure = %v, want the failed read", err)
	}
	if slices.Contains(f.requests, "DELETE /access/users/"+webNames.User) || f.tokens != 0 {
		t.Errorf("a read without an answer replaced the user:\n%s", strings.Join(f.requests, "\n"))
	}
}

// A token Proxmox VE says is gone, by a 404 or by its message, is made again with its user.
func TestTokenGoneRenewsTheUser(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(*http.Request) (*http.Response, error){
		"404": func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: http.NoBody, Request: r}, nil
		},
		"no such token": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, p, held := existingCluster(t)
			if answer != nil {
				tokenReadsAnswered(f, p, answer)
			} else {
				f.token = false
			}
			c, err := p.Ensure(t.Context(), webNames, Access{}, held, func(Credentials) error { return nil })
			if err != nil || c.TokenSecret != "secret-1" || f.tokenCreator != webNames.User {
				t.Fatalf("Ensure = %+v, %v; token by %q", c, err, f.tokenCreator)
			}
		})
	}
}

// A user with a group or a permission Kubehenge did not give it is not replaced for a new token,
// which would drop them, and the error names them.
func TestRenewalKeepsWhatAnAdministratorAdded(t *testing.T) {
	t.Parallel()
	for name, add := range map[string]func(*fakePVE){
		"group": func(f *fakePVE) { f.groups = append(f.groups, "operators") },
		"ACL": func(f *fakePVE) {
			f.acl = append(f.acl, map[string]any{"path": "/vms/9999", "type": "user", "ugid": webNames.User, "roleid": "PVEVMUser", "propagate": 1})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, p, held := existingCluster(t)
			add(f)
			groups, acl := slices.Clone(f.groups), slices.Clone(f.acl)
			held.TokenSecret = ""
			_, err := p.Ensure(t.Context(), webNames, Access{}, held, func(Credentials) error { return nil })
			if err == nil || !strings.Contains(err.Error(), "group operators") && !strings.Contains(err.Error(), "PVEVMUser on /vms/9999") {
				t.Fatalf("Ensure = %v, want the refusal naming what the user holds", err)
			}
			if slices.Contains(f.requests, "DELETE /access/users/"+webNames.User) || !slices.Equal(f.groups, groups) || len(f.acl) != len(acl) {
				t.Errorf("the user was replaced: groups %v, acl %v", f.groups, f.acl)
			}
		})
	}
}

// A deleted token Secret leaves the owner VM in the pool. It is adopted, never made twice, and the
// token is replaced.
func TestOwnerInThePoolIsAdoptedWhenTheTokenSecretIsGone(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.token, f.clusterName = true, "lab"
	p := serveCloud(t, f)
	p.Settings = Settings{Role: "kubehenge-cluster"}
	var recorded []int
	record := func(c Credentials) error { recorded = append(recorded, c.VolumeOwner); return nil }
	ctx, replaced := withTokenReplaced(context.Background())
	c, err := p.Ensure(ctx, webNames, Access{}, Credentials{}, record)
	if err != nil || c.VolumeOwner != 4242 || c.VolumeOwnerNode != "a" {
		t.Fatalf("Ensure = %+v, %v; want the owner 4242 on a", c, err)
	}
	if !*replaced || f.tokens != 1 {
		t.Errorf("token replaced %v, %d tokens made", *replaced, f.tokens)
	}
	if recorded[len(recorded)-1] != 4242 || slices.Contains(f.requests, "POST /nodes/a/qemu") || slices.Contains(f.requests, "GET /cluster/nextid") || f.destroyed {
		t.Errorf("recorded %v, requests %v: the owner VM was made again", recorded, f.requests)
	}
}

func TestOwnerIsCreatedWhenNoneIsInThePool(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.destroyed, f.token, f.clusterName, f.nextIDs = true, true, "lab", []int{4242}
	p := serveCloud(t, f)
	p.Settings = Settings{Role: "kubehenge-cluster"}
	c, err := p.Ensure(context.Background(), webNames, Access{}, Credentials{}, func(Credentials) error { return nil })
	if err != nil || c.VolumeOwner != 4242 || f.destroyed || !slices.Contains(f.requests, "POST /nodes/a/qemu") {
		t.Fatalf("Ensure = %+v, %v, destroyed %v, requests %v", c, err, f.destroyed, f.requests)
	}
}

func TestOwnerOfTheSameNameInAnotherPoolIsNeverTaken(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{"a/local": {"local:4242/vm-4242-pvc-1.raw"}})
	f.pool = "kubehenge/team-b.web"
	f.config["description"] = "kept"
	p := serveCloud(t, f)
	held := Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}

	if found, err := p.isVolumeOwner(context.Background(), webNames, 4242, "a", nil); err != nil || found.ours {
		t.Fatalf("ours = %v, %v", found.ours, err)
	}
	// Nor through its own pool's members, where it is not.
	members, _, err := p.poolMembers(context.Background(), webNames.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := p.isVolumeOwner(context.Background(), webNames, 4242, "a", members); err != nil || found.ours {
		t.Fatalf("through the pool: ours = %v, %v", found.ours, err)
	}
	if _, err := p.Remove(context.Background(), webNames, held, nil, false); err != nil {
		t.Fatal(err)
	}
	if f.destroyed || len(f.volumes["a/local"]) != 1 || f.writes != 0 {
		t.Errorf("another cluster's owner VM was touched: destroyed %v, volumes %v, %d writes", f.destroyed, f.volumes, f.writes)
	}
}

func TestRemoveLeavesAVMThatTookTheRecordedID(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", map[string][]string{})
	f.unlisted = true
	f.config["name"] = "someone-elses"
	p := serveCloud(t, f)
	n, err := NamesFor("kubehenge", "team-a", "web")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := p.Remove(context.Background(), n, Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}, nil, false); err != nil {
		t.Fatal(err)
	}
	if f.destroyed {
		t.Error("destroyed a VM that is not the cluster's volume owner")
	}
}

func TestOwnerOnARemovedNodeNamesTheFix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	held := Credentials{VolumeOwner: 4242, VolumeOwnerNode: "pve3"}
	for _, code := range []int{http.StatusInternalServerError, 595} {
		for name, run := range map[string]func(*Proxmox) error{
			"ensure": func(p *Proxmox) error {
				members, _, err := p.poolMembers(ctx, webNames.Pool)
				if err != nil {
					return err
				}
				_, err = p.ensureVolumeOwner(ctx, webNames, held, members, func(Credentials) error { return nil })
				return err
			},
			"remove": func(p *Proxmox) error {
				_, err := p.Remove(ctx, webNames, held, []string{"local"}, false)
				return err
			},
		} {
			f := newFakePVE("pve3", nil)
			f.members, f.broken, f.brokenCode = []string{"a", "b"}, "pve3", code
			err := run(&Proxmox{Client: serve(t, f)})
			want := "volume owner VM 4242 is on node pve3, which was removed from the Proxmox VE cluster. Move its configuration to a live node: mv /etc/pve/nodes/pve3/qemu-server/4242.conf /etc/pve/nodes/<node>/qemu-server/"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s with %d: got %v, want the removed node's fix", name, code, err)
			}
			for _, r := range f.requests {
				if strings.HasPrefix(r, "DELETE ") || strings.HasPrefix(r, "POST /nodes/") {
					t.Errorf("%s with %d: made the call %s", name, code, r)
				}
			}
		}
	}
}

func TestOwnerOnALiveNodeKeepsThePlainError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakePVE("a", nil)
	f.members, f.broken, f.brokenCode = []string{"a", "b"}, "a", http.StatusInternalServerError
	p := &Proxmox{Client: serve(t, f)}
	held := Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}
	members, _, err := p.poolMembers(ctx, webNames.Pool)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.ensureVolumeOwner(ctx, webNames, held, members, func(Credentials) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "reading volume owner VM 4242") || strings.Contains(err.Error(), "removed from") {
		t.Errorf("got %v, want the plain read error", err)
	}
	if _, err = p.Remove(ctx, webNames, held, []string{"local"}, false); err == nil || strings.Contains(err.Error(), "removed from") {
		t.Errorf("got %v, want a plain error", err)
	}
}

func TestVolumeOwnerRenamedByHandIsPutBack(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.config["name"], f.config["tags"] = "my-idle-vm", volumeOwnerTags
	p := &Proxmox{Client: serve(t, f)}
	ctx, restored := withOwnerRestored(context.Background())
	members, _, err := p.poolMembers(ctx, webNames.Pool)
	if err != nil {
		t.Fatal(err)
	}
	held := Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}
	c, err := p.ensureVolumeOwner(ctx, webNames, held, members, func(Credentials) error { return nil })
	if err != nil || c.VolumeOwner != 4242 {
		t.Fatalf("ensureVolumeOwner = %+v, %v; want owner 4242 kept", c, err)
	}
	if f.config["name"] != webNames.VolumeOwner || f.destroyed || *restored != `renamed to "my-idle-vm"` {
		t.Errorf("name %q, destroyed %v, restored %q", f.config["name"], f.destroyed, *restored)
	}
}

func TestVolumeOwnerWithAnotherNameAndNoOwnerTagsIsLeftAlone(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.config["name"] = "web-cp-0"
	p := &Proxmox{Client: serve(t, f), Settings: Settings{Role: "kubehenge-cluster"}}
	members, _, err := p.poolMembers(context.Background(), webNames.Pool)
	if err != nil {
		t.Fatal(err)
	}
	found, err := p.isVolumeOwner(context.Background(), webNames, 4242, "a", members)
	if err != nil || found.ours || found.misplaced {
		t.Errorf("found %+v, %v; want a machine's VM that took the VMID left alone", found, err)
	}
}

func TestVolumeOwnerMovedToAnotherPoolIsPutBack(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.pool = "elsewhere"
	p := &Proxmox{Client: serve(t, f)}
	ctx, restored := withOwnerRestored(context.Background())
	members, _, err := p.poolMembers(ctx, webNames.Pool)
	if err != nil {
		t.Fatal(err)
	}
	held := Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}
	c, err := p.ensureVolumeOwner(ctx, webNames, held, members, func(Credentials) error { return nil })
	if err != nil || c.VolumeOwner != 4242 {
		t.Fatalf("ensureVolumeOwner = %+v, %v; want owner 4242 kept", c, err)
	}
	if f.pool != webNames.Pool || f.destroyed || *restored != "moved out of its pool" {
		t.Errorf("pool %q, destroyed %v, restored %q", f.pool, f.destroyed, *restored)
	}
}

func TestVolumeOwnerThatIsGoneIsStillCreatedAgain(t *testing.T) {
	t.Parallel()
	f := newFakePVE("a", nil)
	f.destroyed, f.nextIDs = true, []int{4242}
	p := &Proxmox{Client: serve(t, f)}
	ctx, restored := withOwnerRestored(context.Background())
	var recorded []int
	held := Credentials{VolumeOwner: 4242, VolumeOwnerNode: "a"}
	c, err := p.ensureVolumeOwner(ctx, webNames, held, nil, func(c Credentials) error { recorded = append(recorded, c.VolumeOwner); return nil })
	if err != nil || c.VolumeOwner != 4242 || len(recorded) != 1 || f.destroyed {
		t.Fatalf("ensureVolumeOwner = %+v, %v, recorded %v, destroyed %v; want a new owner", c, err, recorded, f.destroyed)
	}
	if *restored != "" || len(f.poolPuts) != 0 {
		t.Errorf("restored %q, pool writes %v; a gone owner has nothing to put back", *restored, f.poolPuts)
	}
}
