package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

type fakeRule struct {
	Type      string
	Affinity  string
	Comment   string
	Strict    bool
	Disable   bool
	Resources []string
	Nodes     []string
}

// fakeHA answers Proxmox VE's HA API. It refuses a rule set Proxmox VE would refuse.
type fakeHA struct {
	mu        sync.Mutex
	nodes     []string
	vms       map[int64]string
	storages  []storageConfig
	resources map[string]string
	rules     map[string]*fakeRule
	haCalls   int
	// unlisted resources were added and ghosts removed by someone else after the controller read the
	// list.
	unlisted map[string]bool
	ghosts   map[string]string
	// refused are the resources Proxmox VE will not add.
	refused map[string]bool
}

func newFakeHA(nodes ...string) *fakeHA {
	return &fakeHA{
		nodes:     nodes,
		vms:       map[int64]string{},
		storages:  []storageConfig{{Storage: "ceph", Shared: 1}, {Storage: "local-lvm"}},
		resources: map[string]string{},
		rules:     map[string]*fakeRule{},
	}
}

func (f *fakeHA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	if strings.HasPrefix(path, "/cluster/ha/") {
		f.haCalls++
	}
	body := map[string]any{}
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	var data any
	var err error
	switch {
	case strings.HasPrefix(path, "/cluster/ha/rules"):
		data, err = f.answerRules(r.Method, path, body)
	case strings.HasPrefix(path, "/cluster/ha/"):
		data, err = f.answerHA(r.Method, path, body)
	default:
		data, err = f.answer(r.Method, path)
	}
	reply := map[string]any{"data": data}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		reply = map[string]any{"message": err.Error()}
	}
	if err := json.NewEncoder(w).Encode(reply); err != nil {
		panic(err)
	}
}

// none is the data of an answer that has none.
var none = json.RawMessage("null")

func text(body map[string]any, key string) string {
	s, ok := body[key].(string)
	if !ok {
		return ""
	}
	return s
}

func (f *fakeHA) answer(method, path string) (any, error) {
	switch {
	case method == http.MethodGet && path == "/cluster/resources":
		vms := make([]map[string]any, 0, len(f.vms))
		for id, node := range f.vms {
			vms = append(vms, map[string]any{"vmid": id, "node": node})
		}
		return vms, nil
	case method == http.MethodGet && path == "/storage":
		return f.storages, nil
	}
	return nil, fmt.Errorf("unexpected %s %s", method, path)
}

func (f *fakeHA) answerHA(method, path string, body map[string]any) (any, error) {
	switch {
	case method == http.MethodGet && path == "/cluster/ha/status/manager_status":
		status := map[string]string{}
		for _, n := range f.nodes {
			status[n] = "online"
		}
		return map[string]any{"manager_status": map[string]any{"node_status": status}}, nil
	case method == http.MethodGet && path == "/cluster/ha/resources":
		var list []map[string]string
		for sid, comment := range f.resources {
			if !f.unlisted[sid] {
				list = append(list, map[string]string{"sid": sid, "comment": comment})
			}
		}
		for sid, comment := range f.ghosts {
			list = append(list, map[string]string{"sid": sid, "comment": comment})
		}
		return list, nil
	case method == http.MethodPost && path == "/cluster/ha/resources":
		sid := text(body, "sid")
		if f.refused[sid] {
			return nil, fmt.Errorf("cannot add %s", sid)
		}
		if _, ok := f.resources[sid]; ok {
			return nil, fmt.Errorf("resource ID '%s' already defined", sid)
		}
		if state := text(body, "state"); state != "started" {
			return nil, fmt.Errorf("state %q", state)
		}
		f.resources[sid] = text(body, "comment")
		return none, nil
	case method == http.MethodGet && strings.HasPrefix(path, "/cluster/ha/resources/"):
		sid := strings.TrimPrefix(path, "/cluster/ha/resources/")
		comment, ok := f.resources[sid]
		if ghost, isGhost := f.ghosts[sid]; isGhost {
			comment, ok = ghost, true
		}
		if !ok {
			return nil, fmt.Errorf("no such resource '%s'", sid)
		}
		return map[string]string{"sid": sid, "comment": comment}, nil
	case method == http.MethodDelete && strings.HasPrefix(path, "/cluster/ha/resources/"):
		return none, f.removeResource(strings.TrimPrefix(path, "/cluster/ha/resources/"))
	}
	return nil, fmt.Errorf("unexpected %s %s", method, path)
}

func (f *fakeHA) answerRules(method, path string, body map[string]any) (any, error) {
	switch {
	case method == http.MethodGet && path == "/cluster/ha/rules":
		list := make([]map[string]any, 0, len(f.rules))
		for id, rule := range f.rules {
			list = append(list, map[string]any{
				"rule": id, "type": rule.Type, "resources": strings.Join(rule.Resources, ","), "nodes": strings.Join(rule.Nodes, ","),
				"comment": rule.Comment, "strict": rule.Strict, "disable": rule.Disable, "affinity": rule.Affinity,
			})
		}
		return list, nil
	case method == http.MethodPost && path == "/cluster/ha/rules":
		id := text(body, "rule")
		if _, ok := f.rules[id]; ok {
			return nil, fmt.Errorf("rule '%s' already defined", id)
		}
		if strict, ok := body["strict"].(float64); text(body, "type") == "node-affinity" && (!ok || strict != 1) {
			return nil, fmt.Errorf("node rule %s is not strict", id)
		}
		rule := &fakeRule{Type: text(body, "type"), Affinity: text(body, "affinity"), Comment: text(body, "comment"), Strict: body["strict"] == float64(1), Resources: splitList(text(body, "resources")), Nodes: splitList(text(body, "nodes"))}
		return none, f.write(id, rule)
	case method == http.MethodGet && strings.HasPrefix(path, "/cluster/ha/rules/"):
		id := strings.TrimPrefix(path, "/cluster/ha/rules/")
		rule, ok := f.rules[id]
		if !ok {
			return nil, fmt.Errorf("no such rule '%s'", id)
		}
		return map[string]string{"rule": id, "type": rule.Type, "comment": rule.Comment, "resources": strings.Join(rule.Resources, ",")}, nil
	case method == http.MethodPut && strings.HasPrefix(path, "/cluster/ha/rules/"):
		id := strings.TrimPrefix(path, "/cluster/ha/rules/")
		old, ok := f.rules[id]
		if !ok || text(body, "type") != old.Type {
			return nil, fmt.Errorf("rule %s: type %q", id, text(body, "type"))
		}
		rule := *old
		rule.Resources = splitList(text(body, "resources"))
		if nodes := text(body, "nodes"); nodes != "" {
			rule.Nodes = splitList(nodes)
		}
		if strict, ok := body["strict"].(float64); ok {
			rule.Strict = strict == 1
		}
		if affinity := text(body, "affinity"); affinity != "" {
			rule.Affinity = affinity
		}
		if disable, ok := body["disable"].(float64); ok {
			rule.Disable = disable == 1
		}
		return none, f.write(id, &rule)
	case method == http.MethodDelete && strings.HasPrefix(path, "/cluster/ha/rules/"):
		delete(f.rules, strings.TrimPrefix(path, "/cluster/ha/rules/"))
		return none, nil
	}
	return nil, fmt.Errorf("unexpected %s %s", method, path)
}

// removeResource purges the resource from the rules, as Proxmox VE does by default.
func (f *fakeHA) removeResource(sid string) error {
	delete(f.ghosts, sid)
	if _, ok := f.resources[sid]; !ok {
		return fmt.Errorf("cannot delete service '%s', not HA managed!", sid) //nolint:revive // Proxmox VE's own message
	}
	delete(f.resources, sid)
	for id, rule := range f.rules {
		rule.Resources = slices.DeleteFunc(rule.Resources, func(r string) bool { return r == sid })
		if len(rule.Resources) == 0 {
			delete(f.rules, id)
		}
	}
	return nil
}

// write keeps the rule if Proxmox VE's checks pass with it.
func (f *fakeHA) write(id string, rule *fakeRule) error {
	old, had := f.rules[id]
	f.rules[id] = rule
	if err := f.feasible(); err != nil {
		if had {
			f.rules[id] = old
		} else {
			delete(f.rules, id)
		}
		return fmt.Errorf("rule '%s' is invalid: %w", id, err)
	}
	return nil
}

func (f *fakeHA) feasible() error {
	onNodes := map[string][]string{}
	for _, rule := range f.rules {
		for _, sid := range rule.Resources {
			if _, ok := f.resources[sid]; !ok {
				return fmt.Errorf("cannot use unmanaged resource(s) %s", sid)
			}
			if rule.Type == "node-affinity" {
				if _, twice := onNodes[sid]; twice {
					return fmt.Errorf("%s is in two node affinity rules", sid)
				}
				onNodes[sid] = rule.Nodes
			}
		}
	}
	for _, rule := range f.rules {
		if rule.Type != "resource-affinity" {
			continue
		}
		if len(rule.Resources) < 2 {
			return errors.New("rule is ineffective as there are less than two resources")
		}
		if rule.Affinity != "negative" {
			return fmt.Errorf("affinity %q", rule.Affinity)
		}
		if len(rule.Resources) > len(f.nodes) {
			return errors.New("rule defines more resources than available nodes")
		}
		located, allowed := 0, map[string]bool{}
		for _, sid := range rule.Resources {
			if nodes, ok := onNodes[sid]; ok {
				located++
				for _, n := range nodes {
					allowed[n] = true
				}
			}
		}
		if len(allowed) < located {
			return errors.New("resources are restricted to less nodes than needed to keep them separate")
		}
	}
	return nil
}

func (f *fakeHA) rule(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.rules[id]; ok {
		return slices.Sorted(slices.Values(r.Resources))
	}
	return nil
}

func (f *fakeHA) haResources() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.resources)
}

// webPool is the Proxmox VE pool of the cluster team-a/web.
const webPool = "kubehenge/team-a.web"

var proxmoxMachineGVK = schema.GroupVersionKind{Group: "infrastructure.cluster.x-k8s.io", Version: proxmoxMachineVersion, Kind: "ProxmoxMachine"}

// controlPlane is a control-plane Machine of web and its ProxmoxMachine, whose VM capmox recorded
// on node.
func controlPlane(name string, vmid int64, node string) (*clusterv1.Machine, *unstructured.Unstructured) {
	m := &clusterv1.Machine{
		Name: name, Namespace: "team-a",
		Labels:     map[string]string{clusterv1.ClusterNameLabel: "web", clusterv1.MachineControlPlaneLabel: ""},
		Finalizers: []string{clusterv1.MachineFinalizer},
		Spec: clusterv1.MachineSpec{
			ClusterName:       "web",
			InfrastructureRef: clusterv1.ContractVersionedObjectReference{APIGroup: proxmoxMachineGVK.Group, Kind: proxmoxMachineGVK.Kind, Name: name},
		},
		Status: clusterv1.MachineStatus{NodeRef: clusterv1.MachineNodeReference{Name: name}},
	}
	pm := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"virtualMachineID": vmid},
		"status": map[string]any{"proxmoxNode": node},
	}}
	pm.SetGroupVersionKind(proxmoxMachineGVK)
	pm.SetNamespace("team-a")
	pm.SetName(name)
	return m, pm
}

func variableOf(name, raw string) clusterv1.ClusterVariable {
	return clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(raw)}}
}

// haFixture is web on shared storage with three control planes joined, on pve1 to pve3.
type haFixture struct {
	t    *testing.T
	pve  *fakeHA
	r    *HAReconciler
	kube client.Client
}

// newHAFixture has HA know the nodes given. The reconciler holds the HA token.
func newHAFixture(t *testing.T, c *clusterv1.Cluster, nodes ...string) *haFixture {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	scheme.AddKnownTypeWithName(proxmoxMachineGVK, &unstructured.Unstructured{})
	pve := newFakeHA(nodes...)
	const controlPlanes = 3
	objs := make([]client.Object, 0, 2+2*controlPlanes)
	objs = append(objs, c)
	for i, n := range []string{"pve1", "pve2", "pve3"} {
		m, pm := controlPlane(fmt.Sprintf("web-cp-%d", i), int64(101+i), n)
		pve.vms[int64(101+i)] = n
		objs = append(objs, m, pm)
	}
	worker := &clusterv1.Machine{Name: "web-md-0", Namespace: "team-a", Labels: map[string]string{clusterv1.ClusterNameLabel: "web"}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&clusterv1.Cluster{}).WithObjects(append(objs, worker)...).Build()
	srv := httptest.NewServer(pve)
	t.Cleanup(srv.Close)
	r := &HAReconciler{
		Client: kube, Machines: kube, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge",
		Proxmox: proxmox.NewClient(srv.URL + "/api2/json"),
		HA:      &HAJobs{Jobs: &inProcessJob{t: t, serve: ServeHARequest, token: proxmox.NewClient(srv.URL + "/api2/json")}},
	}
	return &haFixture{t: t, pve: pve, r: r, kube: kube}
}

// inProcessJob runs a token Job's request as the Job would, its request and result passed as the
// Job and the controller pass them, without the Job.
type inProcessJob struct {
	t     *testing.T
	serve func(context.Context, *proxmox.Client, []byte) (string, error)
	token *proxmox.Client
}

func (j *inProcessJob) Run(ctx context.Context, request any, _ time.Duration) (string, error) {
	j.t.Helper()
	dir := j.t.TempDir()
	raw, err := json.Marshal(request)
	if err != nil {
		j.t.Fatal(err)
	}
	for name, content := range map[string][]byte{TokenJobRequestKey: raw, TokenJobNameKey: []byte("job")} {
		if err = os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			j.t.Fatal(err)
		}
	}
	result := filepath.Join(dir, "termination-log")
	serve := func(ctx context.Context, req []byte) (string, error) { return j.serve(ctx, j.token, req) }
	if err = ServeTokenJob(ctx, dir, "job", result, serve); err != nil {
		j.t.Fatal(err)
	}
	message, err := os.ReadFile(result) //nolint:gosec // the test's own file
	if err != nil {
		j.t.Fatal(err)
	}
	var r TokenJobResult
	if err = json.Unmarshal(message, &r); err != nil {
		j.t.Fatal(err)
	}
	return r.Outcome()
}

func (f *haFixture) reconcile() ctrl.Result {
	f.t.Helper()
	res, err := f.r.Reconcile(f.t.Context(), ctrl.Request{Namespace: "team-a", Name: "web"})
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *haFixture) machine(name string) *clusterv1.Machine {
	f.t.Helper()
	m := &clusterv1.Machine{}
	if err := f.kube.Get(f.t.Context(), client.ObjectKey{Namespace: "team-a", Name: name}, m); err != nil {
		f.t.Fatal(err)
	}
	return m
}

// hooked lists the Machines carrying the HA hook.
func (f *haFixture) hooked() []string {
	f.t.Helper()
	list := &clusterv1.MachineList{}
	if err := f.kube.List(f.t.Context(), list); err != nil {
		f.t.Fatal(err)
	}
	var names []string
	for i := range list.Items {
		if list.Items[i].Annotations[HAHook] != "" {
			names = append(names, list.Items[i].Name)
		}
	}
	return names
}

// add adds a control plane that has joined the cluster.
func (f *haFixture) add(name string, vmid int64, node string) {
	f.t.Helper()
	m, pm := controlPlane(name, vmid, node)
	f.create(m, pm, vmid, node)
}

// addJoining adds a control plane whose node has not joined the cluster yet.
func (f *haFixture) addJoining(name string, vmid int64, node string) {
	f.t.Helper()
	m, pm := controlPlane(name, vmid, node)
	m.Status.NodeRef = clusterv1.MachineNodeReference{}
	f.create(m, pm, vmid, node)
}

func (f *haFixture) create(m *clusterv1.Machine, pm *unstructured.Unstructured, vmid int64, node string) {
	f.t.Helper()
	for _, o := range []client.Object{m, pm} {
		if err := f.kube.Create(f.t.Context(), o); err != nil {
			f.t.Fatal(err)
		}
	}
	f.pve.mu.Lock()
	f.pve.vms[vmid] = node
	f.pve.mu.Unlock()
}

func (f *haFixture) remove(name string) {
	f.t.Helper()
	if err := f.kube.Delete(f.t.Context(), f.machine(name)); err != nil {
		f.t.Fatal(err)
	}
}

func shared() *clusterv1.Cluster { return cluster(variableOf("storage", `"ceph"`)) }

func TestHAKeepsTheControlPlanesApart(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	apart, nodes := haRuleID(webPool, apartRule), haRuleID(webPool, nodesRule)
	f.reconcile()
	if got := f.hooked(); !slices.Equal(got, []string{"web-cp-0", "web-cp-1", "web-cp-2"}) {
		t.Errorf("hooked %v", got)
	}
	if got := f.machine("web-cp-0").Annotations[HAHook]; got != "kubehenge" {
		t.Errorf("hook %q", got)
	}
	resources := f.pve.haResources()
	if len(resources) != 3 || resources["vm:101"] != "Kubehenge cluster kubehenge/team-a.web" {
		t.Errorf("HA resources %v", resources)
	}
	if got := f.pve.rule(apart); !slices.Equal(got, []string{"vm:101", "vm:102", "vm:103"}) {
		t.Errorf("apart %v", got)
	}
	if f.pve.rule(nodes) != nil {
		t.Error("kept to some nodes although the cluster may use every one")
	}

	// A rolling update: the new machine is an HA resource, but the rule keeps the three it names
	// until an old one is gone, as three nodes cannot keep four apart, even when the new VMID is
	// lower than theirs.
	f.add("web-cp-3", 100, "pve1")
	f.addJoining("web-cp-4", 105, "pve2")
	f.reconcile()
	if _, ok := f.pve.haResources()["vm:100"]; !ok {
		t.Error("the new machine is no HA resource")
	}
	if _, ok := f.pve.haResources()["vm:105"]; ok {
		t.Error("a machine that has not joined is an HA resource")
	}
	if got := f.pve.rule(apart); !slices.Equal(got, []string{"vm:101", "vm:102", "vm:103"}) {
		t.Errorf("during the update, apart %v", got)
	}
	f.remove("web-cp-0")
	f.reconcile()
	if _, ok := f.pve.haResources()["vm:101"]; ok {
		t.Error("the deleted machine's VM is still an HA resource")
	}
	if slices.Contains(f.hooked(), "web-cp-0") {
		t.Error("the deleted machine is still held")
	}
	if got := f.pve.rule(apart); !slices.Equal(got, []string{"vm:100", "vm:102", "vm:103"}) {
		t.Errorf("after the update, apart %v", got)
	}
}

func TestHALetsGoOfADeletedCluster(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	f.reconcile()
	c := &clusterv1.Cluster{}
	if err := f.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	c.Finalizers = []string{clusterv1.ClusterFinalizer}
	if err := f.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Delete(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	// Its machines are not deleted yet, but they leave HA at once.
	f.reconcile()
	if got := f.pve.haResources(); len(got) != 0 {
		t.Errorf("HA resources %v", got)
	}
	if got := f.pve.rule(haRuleID(webPool, apartRule)); got != nil {
		t.Errorf("apart %v", got)
	}
	if got := f.hooked(); len(got) != 0 {
		t.Errorf("hooked %v", got)
	}
}

// Someone else added an HA resource, or removed one, after the controller read the list.
func TestHAToleratesChangesMadeMeanwhile(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	ours := HAComment(webPool)
	f.pve.resources["vm:101"] = ours
	f.pve.unlisted = map[string]bool{"vm:101": true}
	f.pve.ghosts = map[string]string{"vm:900": ours}
	f.reconcile()
	if got := f.pve.haResources(); len(got) != 3 {
		t.Errorf("HA resources %v", got)
	}
	if got := f.pve.rule(haRuleID(webPool, apartRule)); len(got) != 3 {
		t.Errorf("apart %v", got)
	}
}

func TestHAKeepsToTheClustersNodes(t *testing.T) {
	t.Parallel()
	c := cluster(variableOf("storage", `"ceph"`), variableOf("allowedNodes", `["pve1","pve2","pve9"]`))
	f := newHAFixture(t, c, "pve1", "pve2", "pve3")
	apart, nodes := haRuleID(webPool, apartRule), haRuleID(webPool, nodesRule)
	f.reconcile()
	if got := f.pve.rule(nodes); !slices.Equal(got, []string{"vm:101", "vm:102", "vm:103"}) {
		t.Errorf("on nodes %v", got)
	}
	f.pve.mu.Lock()
	kept := slices.Clone(f.pve.rules[nodes].Nodes)
	f.pve.mu.Unlock()
	if !slices.Equal(kept, []string{"pve1", "pve2"}) {
		t.Errorf("kept to %v", kept)
	}
	if got := f.pve.rule(apart); len(got) != 2 {
		t.Errorf("two nodes keep two apart, not %v", got)
	}

	keepTo := func(nodes string) {
		t.Helper()
		c := &clusterv1.Cluster{}
		if err := f.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web"}, c); err != nil {
			t.Fatal(err)
		}
		c.Spec.Topology.Variables = []clusterv1.ClusterVariable{variableOf("storage", `"ceph"`)}
		if nodes != "" {
			c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableOf("allowedNodes", nodes))
		}
		if err := f.kube.Update(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		f.reconcile()
	}

	// Every node allowed again: the node rule goes, and the rule keeping them apart takes all three.
	keepTo("")
	if f.pve.rule(nodes) != nil {
		t.Error("still kept to some nodes")
	}
	if got := f.pve.rule(apart); len(got) != 3 {
		t.Errorf("apart %v", got)
	}

	// Fewer nodes: Proxmox VE takes the node rule only once the apart rule names no more VMs than it
	// leaves nodes, and on one node there is nothing to keep apart.
	keepTo(`["pve1","pve2"]`)
	if got := f.pve.rule(apart); len(got) != 2 {
		t.Errorf("on two nodes, apart %v", got)
	}
	if got := f.pve.rule(nodes); len(got) != 3 {
		t.Errorf("on two nodes, on nodes %v", got)
	}
	keepTo(`["pve1"]`)
	if got := f.pve.rule(apart); got != nil {
		t.Errorf("on one node, apart %v", got)
	}
	if got := f.pve.rule(nodes); len(got) != 3 {
		t.Errorf("on one node, on nodes %v", got)
	}

	// All three replaced at once on that one node: Proxmox VE drops the node rule with the last of
	// its VMs, and the new one gets a rule of its own.
	for _, name := range []string{"web-cp-0", "web-cp-1", "web-cp-2"} {
		f.remove(name)
	}
	f.add("web-cp-3", 104, "pve1")
	f.reconcile()
	if got := f.pve.rule(nodes); !slices.Equal(got, []string{"vm:104"}) {
		t.Errorf("after the replacement, on nodes %v", got)
	}
}

func TestHALeavesOutClustersThatDoNotTakePart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cluster *clusterv1.Cluster
	}{
		{"opted out", cluster(variableOf("storage", `"ceph"`), variableOf("proxmoxHA", "false"))},
		{"on local storage", cluster(variableOf("storage", `"local-lvm"`))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHAFixture(t, tc.cluster, "pve1", "pve2", "pve3")
			apart := haRuleID(webPool, apartRule)
			// What an earlier reconcile left while the cluster took part.
			f.pve.resources["vm:101"] = HAComment("kubehenge/team-a.web")
			f.pve.resources["vm:102"] = HAComment("kubehenge/team-a.web")
			f.pve.resources["vm:900"] = "someone else's"
			f.pve.rules[apart] = &fakeRule{Type: "resource-affinity", Affinity: "negative", Comment: HAComment(webPool), Resources: []string{"vm:101", "vm:102"}}
			m := f.machine("web-cp-0")
			m.Annotations = map[string]string{HAHook: "kubehenge"}
			if err := f.kube.Update(t.Context(), m); err != nil {
				t.Fatal(err)
			}
			f.reconcile()
			if got := f.pve.haResources(); len(got) != 1 || got["vm:900"] == "" {
				t.Errorf("HA resources %v", got)
			}
			if f.pve.rule(apart) != nil {
				t.Error("the rule stayed")
			}
			if got := f.hooked(); len(got) != 0 {
				t.Errorf("hooked %v", got)
			}
		})
	}
}

func TestHAWaitsForCapmoxToFindAMovedVM(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	f.reconcile()
	// HA moved web-cp-0's VM. capmox still records pve1 and would look for it there.
	f.pve.mu.Lock()
	f.pve.vms[101] = "pve3"
	f.pve.mu.Unlock()
	f.remove("web-cp-0")
	if res := f.reconcile(); res.RequeueAfter != waitInterval {
		t.Errorf("requeued after %v", res.RequeueAfter)
	}
	if _, ok := f.pve.haResources()["vm:101"]; ok {
		t.Error("still an HA resource")
	}
	if !slices.Contains(f.hooked(), "web-cp-0") {
		t.Fatal("let go before capmox found the VM")
	}
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(proxmoxMachineGVK)
	if err := f.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web-cp-0"}, pm); err != nil {
		t.Fatal(err)
	}
	if got := pm.GetAnnotations()[LocateAnnotation]; got != "pve3" {
		t.Errorf("marked with %q", got)
	}
	// capmox found it.
	if err := unstructured.SetNestedField(pm.Object, "pve3", "status", "proxmoxNode"); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Update(t.Context(), pm); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if slices.Contains(f.hooked(), "web-cp-0") {
		t.Error("still held once capmox knows where the VM is")
	}
}

func TestHAWaitsForTheHAManagerToSizeTheRule(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared())
	if res := f.reconcile(); res.RequeueAfter != waitInterval {
		t.Errorf("requeued after %v", res.RequeueAfter)
	}
	if len(f.pve.haResources()) != 3 {
		t.Errorf("HA resources %v", f.pve.haResources())
	}
	f.pve.mu.Lock()
	f.pve.nodes = []string{"pve1", "pve2"}
	f.pve.mu.Unlock()
	f.reconcile()
	apart := haRuleID(webPool, apartRule)
	if got := f.pve.rule(apart); len(got) != 2 {
		t.Errorf("apart %v", got)
	}
}

func TestHAWithoutItsTokenTakesBackTheHooks(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	f.r.HA = nil
	for _, name := range []string{"web-cp-0", "web-cp-1"} {
		m := f.machine(name)
		m.Annotations = map[string]string{HAHook: "kubehenge"}
		if err := f.kube.Update(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	f.pve.vms[102] = "pve3"
	f.reconcile()
	if got := f.hooked(); !slices.Equal(got, []string{"web-cp-1"}) {
		t.Errorf("hooked %v: web-cp-1 waits for capmox to find its VM, web-cp-0 for nothing", got)
	}
	if f.pve.haCalls != 0 {
		t.Errorf("%d HA calls without the HA token", f.pve.haCalls)
	}
}

// TestHAKeepsOffNodesBelowTheNodeOSsCPULevel has HA keep a Rocky Linux 10 cluster, which needs
// x86-64-v3, off the node whose CPU reaches only v2.
func TestHAKeepsOffNodesBelowTheNodeOSsCPULevel(t *testing.T) {
	t.Parallel()
	c := cluster(variableOf("storage", `"ceph"`), nodeOSVariable(t, "rocky", "10"))
	f := newHAFixture(t, c, "pve1", "pve2", "pve3")
	f.r.Nodes = &fakeNodes{online: []string{"pve1", "pve2", "pve3"}, levels: map[string]int{"pve1": 2}}
	f.reconcile()
	nodes := haRuleID(webPool, nodesRule)
	f.pve.mu.Lock()
	kept := slices.Clone(f.pve.rules[nodes].Nodes)
	f.pve.mu.Unlock()
	if !slices.Equal(kept, []string{"pve2", "pve3"}) {
		t.Errorf("kept to %v, want pve2 and pve3", kept)
	}
}

func TestHANodes(t *testing.T) {
	t.Parallel()
	known := []string{"pve1", "pve2", "pve3"}
	for _, tc := range []struct {
		name    string
		chosen  []string
		storage string
		below   []string
		want    []string
		fails   bool
	}{
		{"every node", nil, "", nil, nil, false},
		{"the chosen", []string{"pve3", "pve1"}, "", nil, []string{"pve1", "pve3"}, false},
		{"those with the storage", nil, "pve2,pve3,pve7", nil, []string{"pve2", "pve3"}, false},
		{"both", []string{"pve1", "pve2"}, "pve2,pve3", nil, []string{"pve2"}, false},
		{"none known", []string{"pve8"}, "", nil, nil, true},
		{"a CPU too old", nil, "", []string{"pve2"}, []string{"pve1", "pve3"}, false},
		{"a CPU too old among the chosen", []string{"pve1", "pve2"}, "", []string{"pve1"}, []string{"pve2"}, false},
	} {
		got, err := haNodes(known, tc.chosen, tc.storage, tc.below)
		if !slices.Equal(got, tc.want) || (err != nil) != tc.fails {
			t.Errorf("%s: %v, %v, want %v, an error: %t", tc.name, got, err, tc.want, tc.fails)
		}
	}
}

func (f *haFixture) recorder() *events.FakeRecorder {
	rec := events.NewFakeRecorder(20)
	f.r.Events = rec
	return rec
}

func haEvents(rec *events.FakeRecorder) []string {
	var got []string
	for {
		select {
		case e := <-rec.Events:
			got = append(got, e)
		default:
			return got
		}
	}
}

// A hand-made HA resource keeps its machine's hook, and the other machines' rules are still kept.
func TestHAForeignResourceIsLeftAloneAndStopsNothing(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	rec := f.recorder()
	f.pve.resources["vm:101"] = "mine"
	f.reconcile()
	if got := f.pve.rule(haRuleID(webPool, apartRule)); !slices.Equal(got, []string{"vm:102", "vm:103"}) {
		t.Errorf("apart %v, want the machines without a hand-made resource", got)
	}
	if got := f.pve.haResources()["vm:101"]; got != "mine" {
		t.Errorf("the hand-made resource has the comment %q", got)
	}
	if got := f.hooked(); len(got) != 3 {
		t.Errorf("hooked %v, want the foreign one kept", got)
	}
	if got := haEvents(rec); len(got) != 1 || !strings.Contains(got[0], "Warning "+HAObjectForeign) || !strings.Contains(got[0], "hand-made") {
		t.Errorf("events %q, want one warning", got)
	}

	f.remove("web-cp-0")
	f.reconcile()
	if got := f.hooked(); !slices.Contains(got, "web-cp-0") {
		t.Errorf("hooked %v: the hook went while a resource holds the VM", got)
	}
	if got := haEvents(rec); len(got) == 0 || !strings.Contains(got[0], "will not destroy") {
		t.Errorf("events %q on deletion", got)
	}
}

// A rule edited by hand is set back, and one whose comment is changed is left alone with an event.
func TestHASetsBackAnEditedRule(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	rec := f.recorder()
	f.reconcile()
	id := haRuleID(webPool, apartRule)
	f.pve.mu.Lock()
	f.pve.rules[id].Disable, f.pve.rules[id].Affinity = true, "positive"
	f.pve.mu.Unlock()
	f.reconcile()
	f.pve.mu.Lock()
	rule := *f.pve.rules[id]
	f.pve.mu.Unlock()
	if rule.Disable || rule.Affinity != "negative" {
		t.Errorf("rule %+v, want it enabled and negative", rule)
	}

	f.pve.mu.Lock()
	f.pve.rules[id].Comment, f.pve.rules[id].Disable = "mine", true
	f.pve.mu.Unlock()
	_ = haEvents(rec)
	f.reconcile()
	f.pve.mu.Lock()
	rule = *f.pve.rules[id]
	f.pve.mu.Unlock()
	if !rule.Disable {
		t.Error("a rule with another comment was written")
	}
	if got := haEvents(rec); len(got) != 1 || !strings.Contains(got[0], "Warning "+HAObjectForeign) {
		t.Errorf("events %q, want one warning", got)
	}
}

// A placement that fails still lets a deleted machine's hook and HA resource go.
func TestHAReleasesDeletedMachinesWhenPlacementFails(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	f.reconcile()
	c := &clusterv1.Cluster{}
	if err := f.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	c.Spec.Topology.Variables = []clusterv1.ClusterVariable{variableOf("storage", `"unseen"`)}
	if err := f.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	f.remove("web-cp-0")
	if _, err := f.r.Reconcile(t.Context(), ctrl.Request{Namespace: "team-a", Name: "web"}); err == nil {
		t.Fatal("the placement error was not returned")
	}
	if got := f.hooked(); slices.Contains(got, "web-cp-0") {
		t.Errorf("hooked %v: the deleted machine still holds its hook", got)
	}
	if _, ok := f.pve.haResources()["vm:101"]; ok {
		t.Error("the deleted machine's HA resource is still there")
	}
}

// A machine whose HA resource cannot be added does not keep a deleting machine's hook.
func TestHAReleasesDeletedMachinesWhenAnotherMachineFails(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	f.reconcile()
	// web-cp-1a sorts before web-cp-2, so the loop reaches it first.
	f.add("web-cp-1a", 104, "pve1")
	f.pve.refused = map[string]bool{"vm:104": true}
	f.remove("web-cp-2")
	if _, err := f.r.Reconcile(t.Context(), ctrl.Request{Namespace: "team-a", Name: "web"}); err == nil {
		t.Fatal("the failed machine's error was not returned")
	}
	if got := f.hooked(); slices.Contains(got, "web-cp-2") {
		t.Errorf("hooked %v: the deleted machine still holds its hook", got)
	}
	if _, ok := f.pve.haResources()["vm:103"]; ok {
		t.Error("the deleted machine's HA resource is still there")
	}
}

// A machine that cannot be read leaves every HA resource in place, since its VM is not known.
func TestHAKeepsResourcesWhenAMachineCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	f.reconcile()
	watching, ok := f.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fake client does not watch")
	}
	f.r.Client = interceptor.NewClient(watching, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*unstructured.Unstructured); ok && key.Name == "web-cp-1" {
			return errors.New("the API server timed out")
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	if _, err := f.r.Reconcile(t.Context(), ctrl.Request{Namespace: "team-a", Name: "web"}); err == nil {
		t.Fatal("the unreadable machine's error was not returned")
	}
	if _, ok := f.pve.haResources()["vm:102"]; !ok {
		t.Error("the HA resource of the machine that could not be read was removed")
	}
}

// Nodes chosen that HA does not know keep the rule that limits the cluster, and say why.
func TestHAKeepsTheNodeRuleWhenNoChosenNodeQualifies(t *testing.T) {
	t.Parallel()
	c := cluster(variableOf("storage", `"ceph"`), variableOf("allowedNodes", `["pve1","pve2"]`))
	f := newHAFixture(t, c, "pve1", "pve2", "pve3")
	f.reconcile()
	nodes := haRuleID(webPool, nodesRule)
	if f.pve.rule(nodes) == nil {
		t.Fatal("no node rule to keep")
	}
	if err := f.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	c.Spec.Topology.Variables = []clusterv1.ClusterVariable{variableOf("storage", `"ceph"`), variableOf("allowedNodes", `["pve8"]`)}
	if err := f.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	rec := f.recorder()
	if _, err := f.r.Reconcile(t.Context(), ctrl.Request{Namespace: "team-a", Name: "web"}); err == nil {
		t.Error("no error for nodes none of which HA knows")
	}
	if got := haEvents(rec); len(got) != 1 || !strings.Contains(got[0], "Warning "+HANoNode) || !strings.Contains(got[0], "pve1, pve2, pve3") {
		t.Errorf("events %q, want one warning that names the nodes", got)
	}
	if f.pve.rule(nodes) == nil {
		t.Error("the node rule was deleted")
	}
}
