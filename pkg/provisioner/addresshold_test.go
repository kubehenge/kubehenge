package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"
	admissionv1 "k8s.io/api/admission/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	corev1 "k8s.io/api/core/v1"
)

// holdVM is a VM of the fake Proxmox VE, with what its guest agent says.
type holdVM struct {
	id     int64
	name   string
	pool   string
	status string
	lock   string
	uptime int64
	addrs  []string
	// silent is a guest agent that answers with an error.
	silent bool
	// live is what the VM's own status says where the resource list is behind.
	live *holdLive
}

// holdLive is the answer of a VM's status read: the VM, gone, or an error.
type holdLive struct {
	name, status string
	uptime       int64
	gone         bool
	err          error
}

// holdProxmox answers the resource list and the guest agents' network reads.
type holdProxmox struct {
	mu      sync.Mutex
	vms     []holdVM
	listErr error
	// hang has every guest agent wait until its request ends.
	hang   bool
	listed int
	asked  int
}

func (p *holdProxmox) Get(ctx context.Context, path string, v any) error {
	p.mu.Lock()
	vms, listErr, hang := slices.Clone(p.vms), p.listErr, p.hang
	if path == "/cluster/resources?type=vm" {
		p.listed++
	} else {
		p.asked++
	}
	p.mu.Unlock()
	if path == "/cluster/resources?type=vm" {
		if listErr != nil {
			return listErr
		}
		list := make([]map[string]any, 0, len(vms))
		for _, vm := range vms {
			list = append(list, map[string]any{
				"vmid": vm.id, "name": vm.name, "pool": vm.pool, "node": "pve1", "type": "qemu",
				"status": vm.status, "lock": vm.lock, "uptime": vm.uptime,
			})
		}
		return remarshal(list, v)
	}
	var node string
	var vmid int64
	if strings.HasSuffix(path, "/status/current") {
		return statusCurrent(vms, path, v)
	}
	if _, err := fmt.Sscanf(path, "/nodes/%s", &node); err != nil {
		return err
	}
	if _, err := fmt.Sscanf(path[strings.Index(path, "/qemu/")+1:], "qemu/%d/agent/network-get-interfaces", &vmid); err != nil {
		return err
	}
	if hang {
		<-ctx.Done()
		return fmt.Errorf("the guest agent of VM %d: %w", vmid, ctx.Err())
	}
	i := slices.IndexFunc(vms, func(vm holdVM) bool { return vm.id == vmid })
	if i < 0 || vms[i].silent {
		return errors.New("500 QEMU guest agent is not running")
	}
	ips := make([]map[string]string, 0, len(vms[i].addrs))
	for _, a := range vms[i].addrs {
		ips = append(ips, map[string]string{"ip-address": a})
	}
	return remarshal(map[string]any{"result": []any{map[string]any{"ip-addresses": ips}}}, v)
}

// statusCurrent answers a VM's own status read, the resource list's values unless the VM has a live answer.
func statusCurrent(vms []holdVM, path string, v any) error {
	var vmid int64
	if _, err := fmt.Sscanf(path[strings.Index(path, "/qemu/")+1:], "qemu/%d/status/current", &vmid); err != nil {
		return err
	}
	i := slices.IndexFunc(vms, func(vm holdVM) bool { return vm.id == vmid })
	if i < 0 {
		return proxmox.ErrNotFound
	}
	live := holdLive{name: vms[i].name, status: vms[i].status, uptime: vms[i].uptime}
	if vms[i].live != nil {
		live = *vms[i].live
	}
	if live.gone {
		return proxmox.ErrNotFound
	}
	if live.err != nil {
		return live.err
	}
	return remarshal(map[string]any{"name": live.name, "status": live.status, "uptime": live.uptime}, v)
}

func remarshal(in, out any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

const holdNetwork = `{"bridge":"vmbr0","ipFamilies":["IPv4","IPv6"],"addresses":["10.0.0.20-10.0.0.40"],"prefix":24,"gateway":"10.0.0.1","ipv6":{"addresses":["2001:db8::20-2001:db8::40"],"prefix":64,"gateway":"2001:db8::1"},"dnsServers":["10.0.0.1","2001:db8::1"]}`

type holdFixture struct {
	t      *testing.T
	kube   client.Client
	pve    *holdProxmox
	events *events.FakeRecorder
	h      *AddressHolds
}

// newHoldFixture is the cluster web on 10.0.0.20 to 10.0.0.40 and 2001:db8::20 to 2001:db8::40, with
// a claim of it, and the machines web-cp-0 and web-cp-1 on VMs 101 and 102, which run.
func newHoldFixture(t *testing.T) *holdFixture {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := errors.Join(clusterv1.AddToScheme(scheme), corev1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	listGVK := proxmoxMachineGVK
	listGVK.Kind += "List"
	scheme.AddKnownTypeWithName(proxmoxMachineGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(listGVK, &unstructured.UnstructuredList{})
	for _, kind := range []string{"IPAddress", "IPAddressClaim"} {
		scheme.AddKnownTypeWithName(ipamVersion.WithKind(kind), &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(ipamVersion.WithKind(kind+"List"), &unstructured.UnstructuredList{})
	}
	c := withAddons(cluster(), map[string]string{"network": holdNetwork, "controlPlaneEndpoint": `"10.0.0.5"`})
	c.Finalizers = []string{"kubehenge.dev/test"}
	claim := ipamObject("IPAddressClaim")
	claim.SetNamespace("team-a")
	claim.SetName("web-md-0-x-0")
	claim.SetLabels(map[string]string{clusterv1.ClusterNameLabel: "web"})
	f := &holdFixture{
		t: t, pve: &holdProxmox{}, events: events.NewFakeRecorder(20),
		kube: fake.NewClientBuilder().WithScheme(scheme).WithObjects(c, claim).Build(),
	}
	f.h = &AddressHolds{
		Client: f.kube, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge", Proxmox: f.pve,
		AgentReads: true, Events: f.events,
	}
	for i := range 2 {
		f.machine(fmt.Sprintf("web-cp-%d", i), int64(101+i))
		f.pve.vms = append(f.pve.vms, holdVM{id: int64(101 + i), name: fmt.Sprintf("web-cp-%d", i), pool: webPool, status: "running", uptime: 3600, addrs: []string{fmt.Sprintf("10.0.0.%d", 21+i)}})
	}
	return f
}

// machine records a ProxmoxMachine of web that names a VM.
func (f *holdFixture) machine(name string, vmid int64) {
	f.t.Helper()
	pm := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"virtualMachineID": vmid}}}
	pm.SetGroupVersionKind(proxmoxMachineGVK)
	pm.SetNamespace("team-a")
	pm.SetName(name)
	pm.SetLabels(map[string]string{clusterv1.ClusterNameLabel: "web"})
	if err := f.kube.Create(context.Background(), pm); err != nil {
		f.t.Fatal(err)
	}
}

// unowned adds a running VM in web's pool that no machine names, with these addresses.
func (f *holdFixture) unowned(vmid int64, addrs ...string) {
	f.pve.vms = append(f.pve.vms, holdVM{id: vmid, name: fmt.Sprintf("stray-%d", vmid), pool: webPool, status: "running", uptime: 3600, addrs: addrs})
}

// create has the gate answer for a new IPAddress of web's claim.
func (f *holdFixture) create(address string, dryRun bool) *admission.Response {
	f.t.Helper()
	pool, prefix, gateway := "web-v4-icip", 24, "10.0.0.1"
	if strings.Contains(address, ":") {
		pool, prefix, gateway = "web-v6-icip", 64, "2001:db8::1"
	}
	raw, err := json.Marshal(map[string]any{
		"apiVersion": ipamVersion.String(), "kind": "IPAddress",
		"metadata": map[string]any{"name": "web-md-0-x-0", "namespace": "team-a"},
		"spec": map[string]any{
			"address": address, "prefix": prefix, "gateway": gateway,
			"poolRef":  map[string]any{"apiGroup": ipamVersion.Group, "kind": "InClusterIPPool", "name": pool},
			"claimRef": map[string]any{"name": "web-md-0-x-0"},
		},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	req := admission.Request{}
	req.Namespace, req.Operation, req.DryRun = "team-a", admissionv1.Create, &dryRun
	req.Object = runtime.RawExtension{Raw: raw}
	r := f.h.Handle(context.Background(), req)
	return &r
}

// holds lists the addresses held, with the VM each is held for.
func (f *holdFixture) holds() map[string]string {
	f.t.Helper()
	list := ipAddressList()
	if err := f.kube.List(context.Background(), list, client.HasLabels{HeldForVMLabel}); err != nil {
		f.t.Fatal(err)
	}
	held := map[string]string{}
	for i := range list.Items {
		a, _, _ := unstructured.NestedString(list.Items[i].Object, "spec", "address")
		held[a] = list.Items[i].GetLabels()[HeldForVMLabel]
	}
	return held
}

func wantHolds(t *testing.T, f *holdFixture, want map[string]string) {
	t.Helper()
	got := f.holds()
	if len(got) != len(want) {
		t.Fatalf("holds %v, want %v", got, want)
	}
	for a, vm := range want {
		if got[a] != vm {
			t.Fatalf("holds %v, want %v", got, want)
		}
	}
}

func gateDenies(t *testing.T, r *admission.Response, contains string) {
	t.Helper()
	if r.Allowed || !strings.Contains(r.Result.Message, contains) {
		t.Fatalf("allowed %v: %q, want a refusal naming %q", r.Allowed, r.Result.Message, contains)
	}
}

func gateAllows(t *testing.T, r *admission.Response) {
	t.Helper()
	if !r.Allowed {
		t.Fatalf("refused: %v", r.Result)
	}
}

func TestAddressGateRefusesAndHoldsAnAddressAnUnownedVMHas(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.unowned(204, "10.0.0.31")
	r := f.create("10.0.0.31", false)
	gateDenies(t, r, "VM 204")
	wantHolds(t, f, map[string]string{"10.0.0.31": "204"})
	list := ipAddressList()
	if err := f.kube.List(t.Context(), list); err != nil {
		t.Fatal(err)
	}
	hold := list.Items[0]
	if hold.GetName() != "held-10-0-0-31" || hold.GetAnnotations()[HeldVMNameAnnotation] != "stray-204" ||
		len(hold.GetOwnerReferences()) != 1 || hold.GetOwnerReferences()[0].Name != "web" {
		t.Errorf("hold %v", hold.Object)
	}
	if pool, _, _ := unstructured.NestedString(hold.Object, "spec", "poolRef", "name"); pool != "web-v4-icip" {
		t.Errorf("pool %q", pool)
	}
	if prefix, _, _ := unstructured.NestedInt64(hold.Object, "spec", "prefix"); prefix != 24 {
		t.Errorf("prefix %d", prefix)
	}
	if gateway, _, _ := unstructured.NestedString(hold.Object, "spec", "gateway"); gateway != "10.0.0.1" {
		t.Errorf("gateway %q", gateway)
	}
	if e := f.events.Events; len(e) != 1 || !strings.HasPrefix(<-e, "Normal AddressHeld 10.0.0.31 is held for VM 204") {
		t.Error("events")
	}
	// The same request again holds nothing twice.
	gateDenies(t, f.create("10.0.0.31", false), "VM 204")
	wantHolds(t, f, map[string]string{"10.0.0.31": "204"})
	if len(f.events.Events) != 0 {
		t.Error("a second event")
	}
	// An address no unowned VM has goes through.
	gateAllows(t, f.create("10.0.0.33", false))
}

func TestAddressGateHoldsEveryAddressOfEveryUnownedVMInTheRanges(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.unowned(204, "10.0.0.31")
	f.unowned(205, "10.0.0.32", "192.0.2.9", "2001:db8::32")
	gateDenies(t, f.create("10.0.0.31", false), "VM 204")
	wantHolds(t, f, map[string]string{"10.0.0.31": "204", "10.0.0.32": "205"})
}

func TestAddressGateHoldsAnIPv6AddressInTheIPv6Pool(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.unowned(204, "10.0.0.31", "2001:db8::31")
	gateDenies(t, f.create("2001:db8::31", false), "VM 204")
	wantHolds(t, f, map[string]string{"2001:db8::31": "204"})
	list := ipAddressList()
	if err := f.kube.List(t.Context(), list); err != nil {
		t.Fatal(err)
	}
	if pool, _, _ := unstructured.NestedString(list.Items[0].Object, "spec", "poolRef", "name"); pool != "web-v6-icip" {
		t.Errorf("pool %q", pool)
	}
}

func TestAddressGateHoldsNothingOnADryRun(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.unowned(204, "10.0.0.31")
	gateDenies(t, f.create("10.0.0.31", true), "VM 204")
	wantHolds(t, f, nil)
}

// A VM ID that a machine names does not make the VM the machine's: Proxmox VE hands a freed ID on.
func TestAddressGateTellsAMachinesVMByNameAndPoolToo(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.machine("prod-a", 204)
	f.pve.vms = append(f.pve.vms, holdVM{id: 204, name: "prod-b", pool: webPool, status: "running", uptime: 3600, addrs: []string{"10.0.0.31"}})
	gateDenies(t, f.create("10.0.0.31", false), "VM 204")
	wantHolds(t, f, map[string]string{"10.0.0.31": "204"})
}

func TestAddressGateAsksNoAgentWhenEveryVMIsOwned(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	gateAllows(t, f.create("10.0.0.21", false))
	if f.pve.listed != 1 || f.pve.asked != 0 {
		t.Errorf("listed %d times, asked %d agents", f.pve.listed, f.pve.asked)
	}
}

func TestAddressGateWaitsForAStartingVMOnly(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.pve.vms = append(f.pve.vms, holdVM{id: 204, name: "stray", pool: webPool, status: "running", uptime: 60, silent: true})
	gateDenies(t, f.create("10.0.0.30", false), "starting")
	f.pve.vms[len(f.pve.vms)-1].uptime = 600
	gateAllows(t, f.create("10.0.0.30", false))
	wantHolds(t, f, nil)
}

func TestAddressGateReadsAVMAgainWhereTheListLagsBehindAReusedID(t *testing.T) {
	t.Parallel()
	reused := func(live *holdLive) *holdFixture {
		f := newHoldFixture(t)
		f.machine("web-md-0-new", 103)
		f.pve.vms = append(f.pve.vms, holdVM{id: 103, name: "old-name", pool: webPool, status: "running", uptime: 3600, addrs: []string{"10.0.0.31"}, live: live})
		return f
	}
	t.Run("the new machine's VM is stopped", func(t *testing.T) {
		t.Parallel()
		f := reused(&holdLive{name: "web-md-0-new", status: "stopped"})
		gateAllows(t, f.create("10.0.0.31", false))
		wantHolds(t, f, nil)
	})
	t.Run("the new machine's VM is running", func(t *testing.T) {
		t.Parallel()
		f := reused(&holdLive{name: "web-md-0-new", status: "running", uptime: 2})
		gateAllows(t, f.create("10.0.0.31", false))
		wantHolds(t, f, nil)
	})
	t.Run("a VM no machine owns", func(t *testing.T) {
		t.Parallel()
		f := reused(&holdLive{name: "stray", status: "running", uptime: 3600})
		gateDenies(t, f.create("10.0.0.31", false), "VM 103 (stray)")
		wantHolds(t, f, map[string]string{"10.0.0.31": "103"})
	})
	t.Run("the VM is gone", func(t *testing.T) {
		t.Parallel()
		f := reused(&holdLive{gone: true})
		gateAllows(t, f.create("10.0.0.31", false))
		wantHolds(t, f, nil)
	})
	t.Run("the read fails", func(t *testing.T) {
		t.Parallel()
		f := reused(&holdLive{err: errors.New("502 Bad Gateway")})
		gateDenies(t, f.create("10.0.0.31", false), "VM 103 (old-name)")
		wantHolds(t, f, map[string]string{"10.0.0.31": "103"})
	})
}

func TestAddressGateLeavesAStoppedVMBe(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.unowned(204, "10.0.0.31")
	f.pve.vms[len(f.pve.vms)-1].status = "stopped"
	gateAllows(t, f.create("10.0.0.31", false))
	if f.pve.asked != 0 {
		t.Errorf("asked %d agents", f.pve.asked)
	}
}

func TestAddressGateRefusesWhenProxmoxVEDoesNotAnswer(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.pve.listErr = errors.New("502 Bad Gateway")
	if r := f.create("10.0.0.30", false); r.Allowed {
		t.Fatal("allowed with no list of the VMs")
	}
	wantHolds(t, f, nil)
}

func TestAddressGateAllowsWhereItCannotTell(t *testing.T) {
	t.Parallel()
	t.Run("an empty list", func(t *testing.T) {
		t.Parallel()
		f := newHoldFixture(t)
		f.pve.vms = nil
		gateAllows(t, f.create("10.0.0.31", false))
	})
	t.Run("no guest agent reads", func(t *testing.T) {
		t.Parallel()
		f := newHoldFixture(t)
		f.unowned(204, "10.0.0.31")
		f.h.AgentReads = false
		gateAllows(t, f.create("10.0.0.31", false))
		if f.pve.listed != 0 {
			t.Errorf("listed %d times", f.pve.listed)
		}
	})
	t.Run("no claim", func(t *testing.T) {
		t.Parallel()
		f := newHoldFixture(t)
		f.unowned(204, "10.0.0.31")
		claim := ipamObject("IPAddressClaim")
		claim.SetNamespace("team-a")
		claim.SetName("web-md-0-x-0")
		if err := f.kube.Delete(t.Context(), claim); err != nil {
			t.Fatal(err)
		}
		gateAllows(t, f.create("10.0.0.31", false))
		if f.pve.listed != 0 {
			t.Errorf("listed %d times", f.pve.listed)
		}
	})
	t.Run("a claim of no cluster", func(t *testing.T) {
		t.Parallel()
		f := newHoldFixture(t)
		f.unowned(204, "10.0.0.31")
		claim := ipamObject("IPAddressClaim")
		if err := f.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web-md-0-x-0"}, claim); err != nil {
			t.Fatal(err)
		}
		claim.SetLabels(nil)
		if err := f.kube.Update(t.Context(), claim); err != nil {
			t.Fatal(err)
		}
		gateAllows(t, f.create("10.0.0.31", false))
		if f.pve.listed != 0 {
			t.Errorf("listed %d times", f.pve.listed)
		}
	})
	t.Run("a cluster that is not Kubehenge's", func(t *testing.T) {
		t.Parallel()
		f := newHoldFixture(t)
		f.unowned(204, "10.0.0.31")
		c := &clusterv1.Cluster{}
		if err := f.kube.Get(t.Context(), webKey, c); err != nil {
			t.Fatal(err)
		}
		c.Spec.Topology.ClassRef.Name = "other"
		if err := f.kube.Update(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		gateAllows(t, f.create("10.0.0.31", false))
		if f.pve.listed != 0 {
			t.Errorf("listed %d times", f.pve.listed)
		}
	})
}

func TestAddressGateSkipsVMsItCannotJudge(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	names, err := NamesFor("kubehenge", "team-a", "web")
	if err != nil {
		t.Fatal(err)
	}
	f.pve.vms = append(f.pve.vms,
		holdVM{id: 301, name: names.VolumeHolders(), pool: webPool, status: "running", uptime: 3600, addrs: []string{"10.0.0.31"}},
		holdVM{id: 302, name: "cloning", pool: webPool, status: "running", lock: "clone", uptime: 3600, addrs: []string{"10.0.0.32"}},
	)
	gateAllows(t, f.create("10.0.0.31", false))
	gateAllows(t, f.create("10.0.0.32", false))
	if f.pve.asked != 0 {
		t.Errorf("asked %d agents", f.pve.asked)
	}
}

func TestAddressGateRefusesWhenTheAgentsAreTooSlow(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	for i := range 40 {
		f.unowned(int64(300+i), fmt.Sprintf("10.0.0.%d", 100+i))
	}
	f.pve.hang = true
	f.h.agentWait, f.h.totalWait = 100*time.Millisecond, 200*time.Millisecond
	start := time.Now()
	if r := f.create("10.0.0.30", false); r.Allowed {
		t.Fatal("allowed with the agents unread")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

// putHold writes a hold as the gate does, for the VM and the name it then had.
func (f *holdFixture) putHold(address string, vmid int64, name string) {
	f.t.Helper()
	ip := ipamObject("IPAddress")
	ip.SetNamespace("team-a")
	ip.SetName("held-" + strings.ReplaceAll(address, ".", "-"))
	ip.SetLabels(map[string]string{HeldForVMLabel: strconv.FormatInt(vmid, 10)})
	ip.SetAnnotations(map[string]string{HeldVMNameAnnotation: name})
	ip.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: clusterv1.GroupVersion.String(), Kind: "Cluster", Name: "web"}})
	ip.Object["spec"] = map[string]any{"address": address}
	if err := f.kube.Create(context.Background(), ip); err != nil {
		f.t.Fatal(err)
	}
}

// guests is the resource list as the watch reads it.
func (f *holdFixture) guests() map[int64]pveGuest {
	out := map[int64]pveGuest{}
	for _, vm := range f.pve.vms {
		out[vm.id] = pveGuest{VMID: vm.id, Name: vm.name, Pool: vm.pool, Type: qemuType, Status: vm.status}
	}
	return out
}

func TestAddressHoldsEndWithTheirVM(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(f *holdFixture)
		kept   bool
	}{
		"the VM runs on": {func(*holdFixture) {}, true},
		"the VM is gone": {func(f *holdFixture) {
			f.pve.vms = slices.DeleteFunc(f.pve.vms, func(vm holdVM) bool { return vm.id == 204 })
		}, false},
		"the VM is stopped":            {func(f *holdFixture) { f.pve.vms[len(f.pve.vms)-1].status = "stopped" }, true},
		"another VM took the ID":       {func(f *holdFixture) { f.pve.vms[len(f.pve.vms)-1].name = "other" }, false},
		"a machine owns the VM now":    {func(f *holdFixture) { f.machine("stray-204", 204) }, false},
		"the cluster is being deleted": {func(f *holdFixture) { f.deleteCluster() }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newHoldFixture(t)
			f.unowned(204, "10.0.0.31")
			f.putHold("10.0.0.31", 204, "stray-204")
			tc.change(f)
			if err := f.h.release(t.Context(), f.guests()); err != nil {
				t.Fatal(err)
			}
			if kept := len(f.holds()) == 1; kept != tc.kept {
				t.Errorf("hold kept %v, want %v", kept, tc.kept)
			}
		})
	}
}

func (f *holdFixture) deleteCluster() {
	f.t.Helper()
	c := &clusterv1.Cluster{}
	if err := f.kube.Get(context.Background(), webKey, c); err != nil {
		f.t.Fatal(err)
	}
	if err := f.kube.Delete(context.Background(), c); err != nil {
		f.t.Fatal(err)
	}
}

func TestAddressHoldsGoByNothingFromAnEmptyList(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	f.putHold("10.0.0.31", 204, "stray-204")
	if err := f.h.release(t.Context(), map[int64]pveGuest{}); err != nil {
		t.Fatal(err)
	}
	wantHolds(t, f, map[string]string{"10.0.0.31": "204"})
}

func TestAddressHoldsLeaveOtherIPAddressesBe(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t)
	ip := ipamObject("IPAddress")
	ip.SetNamespace("team-a")
	ip.SetName("web-md-0-x-0")
	ip.Object["spec"] = map[string]any{"address": "10.0.0.25"}
	if err := f.kube.Create(t.Context(), ip); err != nil {
		t.Fatal(err)
	}
	if err := f.h.release(t.Context(), f.guests()); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Get(t.Context(), client.ObjectKeyFromObject(ip), ipamObject("IPAddress")); apierrors.IsNotFound(err) || err != nil {
		t.Fatalf("the address was released: %v", err)
	}
}
