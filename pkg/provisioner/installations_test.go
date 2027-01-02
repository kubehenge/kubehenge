package provisioner

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	reconciling "sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func berlinTwin(t *testing.T, kube client.Client) client.ObjectKey {
	t.Helper()
	c := cluster(variableOf("storage", `"local-lvm"`), variableOf(LocationVariable, `"berlin"`))
	c.Namespace, c.ResourceVersion = "team-b", ""
	m, pm := controlPlane("web-cp-0", 101, "pve1")
	m.Namespace, m.ResourceVersion = "team-b", ""
	pm.SetNamespace("team-b")
	pm.SetResourceVersion("")
	pm.SetLabels(map[string]string{clusterv1.ClusterNameLabel: "web"})
	for _, o := range []client.Object{c, m, pm} {
		if err := kube.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	return client.ObjectKeyFromObject(c)
}

func TestTwoInstallationsWithEqualIDsNeverCross(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	twin := berlinTwin(t, f.kube)
	here := f.inventory(guestIn(101, "web-cp-0", inventoryPool) + "," + guestIn(201, "stray-here", inventoryPool))
	here.Client = ScopedClient(f.kube, FirstLocation)
	there := &VMInventory{
		Client: ScopedClient(f.kube, "berlin"), Reader: f.kube, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge", Location: "berlin",
		Proxmox: fakeProxmox{"/cluster/resources?type=vm": "[" + guestIn(202, "stray-there", "kubehenge/team-b.web") + "]"},
		Events:  f.events,
	}
	for _, i := range []*VMInventory{here, there} {
		if err := i.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for key, missing := range map[client.ObjectKey]bool{webKey: false, twin: true} {
		c := &clusterv1.Cluster{}
		if err := f.kube.Get(t.Context(), key, c); err != nil {
			t.Fatal(err)
		}
		if meta.IsStatusConditionTrue(c.Status.Conditions, VMsMissingCondition) != missing {
			t.Errorf("%s: missing is not %v", key, missing)
		}
	}
	for name, want := range map[string]int64{UnownedVMsName: 201, UnownedVMsName + "-berlin": 202} {
		cm := configMap(t, f.kube, name)
		u, err := ParseUnownedVMs(cm)
		if err != nil || len(u.VMs) != 1 || u.VMs[0].VMID != want {
			t.Errorf("%s: %+v %v, want VM %d only", name, u.VMs, err, want)
		}
	}
}

func TestAnAddressHoldIsReleasedOnlyByItsOwnInstallation(t *testing.T) {
	t.Parallel()
	f := addressClient(t)
	first := &AddressHolds{Client: f, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge"}
	berlin := &AddressHolds{Client: f, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge", Location: "berlin"}
	for _, h := range []*AddressHolds{first, berlin} {
		hold := ipamObject("IPAddress")
		hold.SetNamespace("team-a")
		hold.SetName("held-" + h.Location)
		labels := map[string]string{HeldForVMLabel: "101"}
		if h.Location != "" {
			labels[LocationLabel] = h.Location
		}
		hold.SetLabels(labels)
		if err := f.Create(t.Context(), hold); err != nil {
			t.Fatal(err)
		}
	}
	if err := berlin.release(t.Context(), map[int64]pveGuest{999: {}}); err != nil {
		t.Fatal(err)
	}
	left := ipAddressList()
	if err := f.List(t.Context(), left); err != nil {
		t.Fatal(err)
	}
	if len(left.Items) != 1 || left.Items[0].GetName() != "held-" {
		t.Errorf("holds left: %v", left.Items)
	}
}

func TestAnAddressHeldForALocationStaysItsOwn(t *testing.T) {
	t.Parallel()
	f := addressClient(t)
	first := &AddressHolds{Client: f, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge"}
	berlin := &AddressHolds{Client: f, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge", Location: "berlin"}
	refused := ipamObject("IPAddress")
	refused.SetNamespace("team-a")
	if err := berlin.hold(t.Context(), cluster(), refused, &pveGuest{VMID: 101, Name: "stray"}, netip.MustParseAddr("192.0.2.20")); err != nil {
		t.Fatal(err)
	}
	for _, h := range []*AddressHolds{first, berlin} {
		want := 1
		if h == berlin {
			want = 0
		}
		if err := h.release(t.Context(), map[int64]pveGuest{999: {}}); err != nil {
			t.Fatal(err)
		}
		left := ipAddressList()
		if err := f.List(t.Context(), left); err != nil {
			t.Fatal(err)
		}
		if len(left.Items) != want {
			t.Fatalf("location %q: %d holds left, want %d", h.Location, len(left.Items), want)
		}
	}
}

type visits struct {
	mu   sync.Mutex
	seen []string
	hang chan struct{}
}

//nolint:ireturn // Route takes any reconciler
func (r *visits) at(where string) reconciling.Reconciler {
	return reconciling.Func(func(ctx context.Context, req reconciling.Request) (reconciling.Result, error) {
		if where == "berlin" && r.hang != nil {
			select {
			case <-r.hang:
			case <-ctx.Done():
			}
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.seen = append(r.seen, where+" "+req.String())
		return reconciling.Result{}, nil
	})
}

func (r *visits) taken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := slices.Clone(r.seen)
	r.seen = nil
	slices.Sort(out)
	return out
}

//nolint:ireturn // Route gives any reconciler
func routedTo(kube client.Client, r *visits) (reconciling.Reconciler, *Installations) {
	s := &Installations{Reader: kube, Namespace: "kubehenge-system", Build: func(a LocationAccess) (*Installation, error) {
		return &Installation{Cluster: r.at(a.Location.ID)}, nil
	}}
	route := s.Route(r.at(FirstLocation), ClusterKey(kube), ofCluster)
	return route, s
}

func routeFixture(t *testing.T, ids ...string) client.Client {
	t.Helper()
	objs := append(make([]client.Object, 0, 2+len(ids)), locationObject("berlin", "https://192.0.2.9:8006", nil), locationSecret("berlin", berlinToken))
	for _, id := range ids {
		c := onLocation(t, id, "ceph", "vmbr1")
		c.Name = "on-" + id
		objs = append(objs, c)
	}
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
}

func reqFor(name string) reconciling.Request {
	return reconciling.Request{Namespace: "team-a", Name: name}
}

func TestEachClusterGoesToItsOwnInstallation(t *testing.T) {
	t.Parallel()
	kube := routeFixture(t, "", "berlin", "rome")
	seen := &visits{}
	// Twice, each time with a fresh route, as after a restart of the controller.
	for range 2 {
		route, _ := routedTo(kube, seen)
		for name, want := range map[string]string{
			"on-":       "local team-a/on-",
			"on-berlin": "berlin team-a/on-berlin",
			"on-rome":   "",
		} {
			_, err := route.Reconcile(t.Context(), reqFor(name))
			if got := strings.Join(seen.taken(), ", "); got != want || (err != nil) != (want == "") {
				t.Errorf("%s reached %q with %v, want %q", name, got, err, want)
			}
		}
		if _, err := route.Reconcile(t.Context(), reqFor("gone")); err != nil {
			t.Fatal(err)
		}
		if got := seen.taken(); !slices.Equal(got, []string{"berlin team-a/gone", "local team-a/gone"}) {
			t.Errorf("a gone cluster reached %q", got)
		}
	}
}

func TestAHungInstallationLeavesTheOtherItsPace(t *testing.T) {
	t.Parallel()
	seen := &visits{hang: make(chan struct{})}
	route, installations := routedTo(routeFixture(t, "", "berlin"), seen)
	if _, err := installations.Of(t.Context(), "berlin"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range locationShare {
		wg.Go(func() { _, _ = route.Reconcile(t.Context(), reqFor("on-berlin")) })
	}
	deadline := time.After(10 * time.Second)
	for !full(route) {
		select {
		case <-deadline:
			t.Fatal("the hung installation never filled its share")
		case <-time.After(time.Millisecond):
		}
	}
	result, err := route.Reconcile(t.Context(), reqFor("on-berlin"))
	if err != nil || result.RequeueAfter != locationBusyAgain {
		t.Fatalf("a third on the hung installation: %+v %v", result, err)
	}
	if _, err := route.Reconcile(t.Context(), reqFor("on-")); err != nil {
		t.Fatal(err)
	}
	if got := seen.taken(); !slices.Equal(got, []string{"local team-a/on-"}) {
		t.Errorf("reached %q", got)
	}
	close(seen.hang)
	wg.Wait()
}

func full(route reconciling.Reconciler) bool {
	r, ok := route.(*locationRoute)
	if !ok {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.busy["berlin"] >= locationShare
}

func configMap(t *testing.T, kube client.Client, name string) *corev1.ConfigMap {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: name}, cm); err != nil {
		t.Fatal(err)
	}
	return cm
}

func addressClient(t *testing.T) client.Client {
	t.Helper()
	scheme := testScheme(t)
	address := ipamVersion.WithKind("IPAddress")
	scheme.AddKnownTypeWithName(address, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(ipamVersion.WithKind("IPAddressList"), &unstructured.UnstructuredList{})
	return fake.NewClientBuilder().WithScheme(scheme).Build()
}

func TestAClusterOnALocationIsGivenThatLocationsProxmox(t *testing.T) {
	t.Parallel()
	for name, ca := range map[string]string{"its own CA": "BERLIN CA", "a public certificate": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := storageCluster()
			first, berlin := &fakeCloud{}, &fakeCloud{}
			r, kube := newReconciler(t, first, c)
			at := r.AtLocation(berlin, "kubehenge", Endpoint{URL: "https://192.0.2.9:8006", CA: ca})
			if err := reconcile(t, at, c); err != nil {
				t.Fatal(err)
			}
			s := &corev1.Secret{}
			if err := kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web-proxmox"}, s); err != nil {
				t.Fatal(err)
			}
			manifest := string(s.Data[workloadSecret+".yaml"])
			if !strings.Contains(manifest, "https://192.0.2.9:8006/api2/json") || !strings.Contains(manifest, ca) {
				t.Errorf("the cluster's Secret: %s", manifest)
			}
			hcp := &unstructured.Unstructured{}
			hcp.SetGroupVersionKind(helmChartProxyGVK)
			if err := kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web-proxmox-ccm"}, hcp); err != nil {
				t.Fatal(err)
			}
			values, _, _ := unstructured.NestedString(hcp.Object, "spec", "valuesTemplate")
			if strings.Contains(values, "ca-certificates.crt") != (ca != "") {
				t.Errorf("the trust store of the charts: %s", values)
			}
			if first.created != 0 || berlin.created == 0 {
				t.Errorf("accounts made on the first %d, on the location %d", first.created, berlin.created)
			}
		})
	}
}
