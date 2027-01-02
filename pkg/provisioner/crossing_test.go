package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	reconciling "sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func inBerlin(t *testing.T, kube client.Client, objs ...client.Object) {
	t.Helper()
	for _, o := range append(objs, locationObject("berlin", "https://192.0.2.9:8006", nil), locationSecret("berlin", berlinToken)) {
		o.SetNamespace(cmp.Or(o.GetNamespace(), "team-b"))
		o.SetResourceVersion("")
		if err := kube.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
}

func installationsOf(r client.Reader, berlin *Installation) *Installations {
	return &Installations{Reader: r, Namespace: "kubehenge-system", Build: func(LocationAccess) (*Installation, error) { return berlin, nil }}
}

func reconcileOf(namespace, name string) reconciling.Request {
	return reconciling.Request{Namespace: namespace, Name: name}
}

func berlinMachines(t *testing.T) []client.Object {
	t.Helper()
	c := cluster(variableOf("storage", `"ceph"`), variableOf(LocationVariable, `"berlin"`))
	c.Namespace = "team-b"
	objs := append(make([]client.Object, 0, 7), c)
	for i, node := range []string{"pve1", "pve2", "pve3"} {
		m, pm := controlPlane(fmt.Sprintf("web-cp-%d", i), int64(101+i), node)
		m.Namespace = "team-b"
		pm.SetNamespace("team-b")
		objs = append(objs, m, pm)
	}
	return objs
}

func TestHAOfTwoLocationsWithEqualIDsNeverCrosses(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, cluster(variableOf("storage", `"ceph"`)), "pve1", "pve2", "pve3")
	inBerlin(t, f.kube, berlinMachines(t)...)
	there := newFakeHA("pve1", "pve2", "pve3")
	for i, node := range there.nodes {
		there.vms[int64(101+i)] = node
	}
	srv := httptest.NewServer(there)
	t.Cleanup(srv.Close)
	second := &HAReconciler{
		Client: f.kube, Machines: f.kube, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge",
		Proxmox: proxmox.NewClient(srv.URL + "/api2/json"),
		HA:      &HAJobs{Jobs: &inProcessJob{t: t, serve: ServeHARequest, token: proxmox.NewClient(srv.URL + "/api2/json")}},
	}
	route := installationsOf(f.kube, &Installation{HA: second}).Route(f.r, ClusterKey(f.kube), ofHA)
	run := func(namespace string) {
		t.Helper()
		if _, err := route.Reconcile(t.Context(), reconcileOf(namespace, "web")); err != nil {
			t.Fatal(err)
		}
	}
	run("team-a")
	if len(there.resources) != 0 || len(there.rules) != 0 {
		t.Fatalf("the first's cluster wrote to the location: %v", there.resources)
	}
	run("team-b")
	resources, rules := len(there.resources), len(there.rules)
	if resources != 3 || rules == 0 || len(f.pve.resources) != 3 {
		t.Fatalf("resources %d here, %d and %d rules there", len(f.pve.resources), resources, rules)
	}
	if err := f.kube.Delete(t.Context(), readCluster(t, f.kube, "web")); err != nil {
		t.Fatal(err)
	}
	run("team-a")
	if len(f.pve.rules) != 0 || len(there.resources) != resources || len(there.rules) != rules {
		t.Errorf("after the first's cluster went: %d rules here, %d resources and %d rules there", len(f.pve.rules), len(there.resources), len(there.rules))
	}
}

type guestVisits struct{ ran []int64 }

func (g *guestVisits) Run(_ context.Context, vmid int64, _ string, _ time.Duration) (string, error) {
	g.ran = append(g.ran, vmid)
	return "", nil
}

func (*guestVisits) Running(context.Context, int64) (bool, error) { return true, nil }

func TestGuestRepairsStayInTheirLocation(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, cluster(), "pve1")
	inBerlin(t, f.kube, berlinMachines(t)...)
	for _, location := range []string{FirstLocation, "berlin"} {
		g := &guestVisits{}
		(&RKE2Units{Client: ScopedClient(f.kube, location), Reader: f.kube, ClassNamespace: "kubehenge-system", Guests: g}).look(t.Context())
		slices.Sort(g.ran)
		if !slices.Equal(g.ran, []int64{101, 102, 103}) {
			t.Errorf("%s ran scripts in %v", location, g.ran)
		}
	}
}

func TestVMFirewallOfTwoLocationsWithEqualIDsNeverCrosses(t *testing.T) {
	t.Parallel()
	here, there := newFWFixture(t), newFWFixture(t, func(c *clusterv1.Cluster) { c.Namespace = "team-b" })
	c := &clusterv1.Cluster{}
	if err := there.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-b", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	addVariable(c, LocationVariable, `"berlin"`)
	objs := append(make([]client.Object, 0, 4), c)
	machine := &clusterv1.Machine{}
	if err := there.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-b", Name: "web-cp-x7k2p"}, machine); err != nil {
		t.Fatal(err)
	}
	pm, pc := proxmoxMachineObject(), proxmoxClusterObject()
	for name, o := range map[string]client.Object{"web-cp-x7k2p": pm, "web-x1": pc} {
		if err := there.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-b", Name: name}, o); err != nil {
			t.Fatal(err)
		}
	}
	inBerlin(t, here.kube, append(objs, machine, pm, pc)...)
	second := there.newReconciler()
	second.Client, second.Reader = here.kube, here.kube
	route := installationsOf(here.kube, &Installation{VMFirewall: second}).Route(here.r, MachineKey(here.kube), ofVMFirewall)
	written := func(f *firewallFixture) bool { return len(f.vm().ipsets) > 0 }
	if _, err := route.Reconcile(t.Context(), reconcileOf("team-a", "web-cp-x7k2p")); err != nil {
		t.Fatal(err)
	}
	if !written(here) || written(there) {
		t.Fatalf("the first's machine: written here %v, there %v", written(here), written(there))
	}
	if _, err := route.Reconcile(t.Context(), reconcileOf("team-b", "web-cp-x7k2p")); err != nil {
		t.Fatal(err)
	}
	if !written(there) {
		t.Error("the location's machine was not written")
	}
}

func TestDeletingAClusterRemovesOnlyFromItsLocation(t *testing.T) {
	t.Parallel()
	here := storageCluster()
	there := cluster(variableOf("storage", `"local-lvm"`), variableOf(LocationVariable, `"berlin"`))
	there.Namespace, there.Finalizers = "team-b", []string{Finalizer}
	there.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	first, berlin := &fakeCloud{}, &fakeCloud{}
	r, kube := newReconciler(t, first, here, there, credentialsSecret(there, Credentials{VolumeOwner: 4242, VolumeOwnerNode: "pve"}, true))
	inBerlin(t, kube)
	at := r.AtLocation(berlin, "kubehenge", Endpoint{URL: "https://192.0.2.9:8006"})
	route := installationsOf(kube, &Installation{Cluster: at}).Route(r, ClusterKey(kube), ofCluster)
	if _, err := route.Reconcile(t.Context(), reconcileOf("team-b", "web")); err != nil {
		t.Fatal(err)
	}
	if len(first.removed)+len(first.removedHeld) != 0 || len(berlin.removed)+len(berlin.removedHeld) == 0 {
		t.Errorf("removed on the first %v, on the location %v", first.removed, berlin.removed)
	}
}

func TestALocationsClustersAreNotHeldToTheFirstsVMIDRange(t *testing.T) {
	t.Parallel()
	h, _ := hooksFor(t)
	class := &clusterv1.ClusterClass{}
	class.Annotations = map[string]string{SiteVMIDRangeAnnotation: "10000-10999"}
	class.Spec.Variables = []clusterv1.ClusterClassVariable{{Name: VMIDRangeVariable}}
	classOf := func(context.Context) (*clusterv1.ClusterClass, error) { return class, nil }
	c := cluster(variableOf(LocationVariable, `"berlin"`))
	if err := giveSiteVMIDRange(t.Context(), c, classOf); err != nil {
		t.Fatal(err)
	}
	if _, set, _ := optionalVariable[VMIDRange](c, VMIDRangeVariable); set {
		t.Error("a further location's cluster was given the first's range")
	}
	addVariable(c, VMIDRangeVariable, `{"start":10500,"end":11499}`)
	v := &ClusterValidator{Hooks: h}
	if err := v.checkSharedVMIDRange(t.Context(), h.reads(), c, class); err != nil {
		t.Errorf("held to the first's range: %v", err)
	}
}

func unreachedHooks(t *testing.T, objs ...client.Object) (*Hooks, *fakeNodes) {
	t.Helper()
	ready := &metav1.Condition{Status: metav1.ConditionTrue}
	h, _ := hooksFor(t, append(objs, locationObject("berlin", "https://192.0.2.9:8006", ready))...)
	first := &fakeNodes{online: []string{"pve1"}}
	h.Nodes, h.Sites = first, fakeSites{sites: &Sites{Nodes: []string{"pve1"}}}
	h.Locations = installationsOf(h.Reader, nil)
	return h, first
}

func TestAnUnbuildableLocationIsNeverCheckedAgainstTheFirst(t *testing.T) {
	t.Parallel()
	h, first := unreachedHooks(t)
	v := &ClusterValidator{Hooks: h}
	old := onLocation(t, "berlin", "ceph", "vmbr1")
	if _, err := v.ValidateCreate(t.Context(), old); err == nil || !strings.Contains(err.Error(), "holds no token") {
		t.Errorf("a new cluster: %v", err)
	}
	next := old.DeepCopy()
	addVariable(next, allowedNodesVariable, `["berlin1"]`)
	warnings, err := v.ValidateUpdate(t.Context(), old, next)
	if err != nil || !slices.Contains(warnings, uncheckedChange) {
		t.Errorf("a change: %v %v", warnings, err)
	}
	if first.asked != 0 {
		t.Errorf("the first was asked %d times", first.asked)
	}
}

func TestPlacementPatchesAskTheClustersOwnLocation(t *testing.T) {
	t.Parallel()
	c := onLocation(t, "berlin", "ceph", "vmbr1")
	raw, err := json.Marshal(runtimehooksv1.Builtins{Cluster: &runtimehooksv1.ClusterBuiltins{Name: c.Name, Namespace: c.Namespace}})
	if err != nil {
		t.Fatal(err)
	}
	req := &runtimehooksv1.GeneratePatchesRequest{
		Variables: []runtimehooksv1.Variable{{Name: runtimehooksv1.BuiltinsName, Value: apiextensionsv1.JSON{Raw: raw}}},
		Items: []runtimehooksv1.GeneratePatchesRequestItem{{
			UID:             "cluster",
			HolderReference: runtimehooksv1.HolderReference{Kind: clusterSpecKind, FieldPath: "spec.infrastructureRef"},
		}},
	}
	req.Items[0].Object.Raw = []byte(`{"kind":"ProxmoxClusterTemplate","spec":{"template":{"spec":{}}}}`)
	patch := func(h *Hooks) *runtimehooksv1.GeneratePatchesResponse {
		resp := &runtimehooksv1.GeneratePatchesResponse{}
		h.GeneratePatches(t.Context(), req, resp)
		return resp
	}
	h, first := unreachedHooks(t, c.DeepCopy())
	if resp := patch(h); resp.Status != runtimehooksv1.ResponseStatusFailure || first.asked != 0 {
		t.Errorf("unbuildable: %s %s, the first asked %d times", resp.Status, resp.Message, first.asked)
	}
	h, first = unreachedHooks(t, c.DeepCopy(), locationSecret("berlin", berlinToken))
	there := *h
	there.Nodes, there.Sites = &fakeNodes{online: []string{"berlin1"}}, nil
	h.Locations = installationsOf(h.Reader, &Installation{Hooks: &there})
	resp := patch(h)
	if resp.Status != runtimehooksv1.ResponseStatusSuccess || len(resp.Items) != 1 || !strings.Contains(string(resp.Items[0].Patch), "berlin1") || first.asked != 0 {
		t.Errorf("%s %s %+v, the first asked %d times", resp.Status, resp.Message, resp.Items, first.asked)
	}
}

func TestAnExtraSecretIsNeverAnotherLocationsOwn(t *testing.T) {
	t.Parallel()
	home := locationObject("home", "https://192.0.2.9:8006", nil)
	if err := unstructured.SetNestedField(home.Object, true, "spec", "proxmoxHA"); err != nil {
		t.Fatal(err)
	}
	other := locationSecret("home-ha", "root@pam!t=other")
	h, reader := hooksFor(t, home, locationSecret("home", berlinToken), other)
	var got LocationAccess
	s := &Installations{Reader: h.Reader, Namespace: "kubehenge-system", Build: func(a LocationAccess) (*Installation, error) {
		got = a
		return &Installation{}, nil
	}}
	if _, err := s.Of(t.Context(), "home"); err != nil || got.HAToken != "" {
		t.Fatalf("HA token %q of another location, %v", got.HAToken, err)
	}
	own := locationSecret("home", "root@pam!ha=own")
	own.Name = "location-home.ha"
	if err := reader.Create(t.Context(), own); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Of(t.Context(), "home"); err != nil || got.HAToken != "root@pam!ha=own" {
		t.Errorf("HA token %q, %v", got.HAToken, err)
	}
}

func TestHAThatCannotBeSetSaysWhyAndLeavesTheRest(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, cluster(variableOf("storage", `"ceph"`)), "pve1")
	f.r.HA, f.r.Off = nil, "no usable token"
	f.reconcile()
	cond := apimeta.FindStatusCondition(readCluster(t, f.kube, "web").Status.Conditions, HARulesPendingCondition)
	if cond == nil || cond.Message != "no usable token" || len(f.pve.resources) != 0 {
		t.Errorf("condition %+v, resources %v", cond, f.pve.resources)
	}
}
