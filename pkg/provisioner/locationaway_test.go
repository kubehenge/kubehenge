package provisioner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

func TestALocationIsAwayAfter30SecondsAcrossRestartsAndTouchedOnceOnReturn(t *testing.T) {
	t.Parallel()
	gone := httptest.NewTLSServer(http.NotFoundHandler())
	gone.Close()
	home := onLocation(t, "berlin", "ceph", "vmbr1")
	m, pm := controlPlane("web-cp-0", 101, "pve1")
	theirs, _ := controlPlane("web-cp-1", 102, "pve1")
	theirs.Annotations = map[string]string{clusterv1.MachineSkipRemediationAnnotation: "mine"}
	pm.SetLabels(map[string]string{clusterv1.ClusterNameLabel: home.Name})
	m.Labels[clusterv1.ClusterNameLabel], theirs.Labels[clusterv1.ClusterNameLabel] = home.Name, home.Name
	first, c := keeperOf(t, locationObject("berlin", gone.URL, nil), locationSecret("berlin", berlinToken), home, m, theirs, pm)
	cut := time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC)
	now := cut
	first.Now = func() time.Time { return now }
	run := func(k *LocationKeeper) {
		t.Helper()
		if err := k.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	read := func(o client.Object) {
		t.Helper()
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(o), o); err != nil {
			t.Fatal(err)
		}
	}
	run(first)
	read(m)
	if _, held := m.Annotations[clusterv1.MachineSkipRemediationAnnotation]; held {
		t.Fatal("held at the first failed read")
	}
	now = cut.Add(time.Hour)
	again := &LocationKeeper{
		Client: c, Reader: c, Namespace: first.Namespace, ClassNamespace: first.ClassNamespace,
		CapmoxNamespace: first.CapmoxNamespace, Now: first.Now,
	}
	run(again)
	read(m)
	read(theirs)
	read(home)
	if _, held := m.Annotations[clusterv1.MachineSkipRemediationAnnotation]; !held || m.Annotations[HoldSinceAnnotation] != "" {
		t.Errorf("annotations %v", m.Annotations)
	}
	if got := theirs.Annotations; got[clusterv1.MachineSkipRemediationAnnotation] != "mine" || got[HoldAnnotation] != "" {
		t.Errorf("a person's own skip: %v", got)
	}
	if why := LocationAway(home); !strings.Contains(why, "not reachable since 2027-01-01 06:00 UTC") {
		t.Errorf("the cluster says %q", why)
	}
	u := NewLocationObject()
	u.SetNamespace("kubehenge-system")
	u.SetName("berlin")
	read(u)
	patch := client.MergeFrom(u.DeepCopy())
	if err := unstructured.SetNestedField(u.Object, berlinPVE(t).URL, "spec", "url"); err != nil {
		t.Fatal(err)
	}
	if err := c.Patch(t.Context(), u, patch); err != nil {
		t.Fatal(err)
	}
	run(again)
	read(pm)
	touched := pm.GetAnnotations()[locationReturned]
	if touched == "" {
		t.Fatal("not touched on return")
	}
	now = now.Add(time.Minute)
	run(again)
	read(pm)
	if got := pm.GetAnnotations()[locationReturned]; got != touched {
		t.Errorf("touched again: %q", got)
	}
}

func TestTheHoldEndsAfterAFullReadAndTheGraceStartsAtTheReturn(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	own := f.machine(heldFirst)
	own.Annotations = map[string]string{clusterv1.MachineSkipRemediationAnnotation: "mine"}
	if err := f.kube.Update(t.Context(), own); err != nil {
		t.Fatal(err)
	}
	c := &clusterv1.Cluster{}
	if err := f.kube.Get(t.Context(), webKey, c); err != nil {
		t.Fatal(err)
	}
	keeper := &LocationKeeper{Client: f.kube, Reader: f.kube}
	if err := keeper.holdCluster(t.Context(), c, "location berlin not reachable since then"); err != nil {
		t.Fatal(err)
	}
	f.nodeNotReady()
	nodes := f.pve["/cluster/resources?type=node"]
	delete(f.pve, "/cluster/resources?type=node")
	if _, err := f.watch.read(t.Context()); err == nil {
		t.Fatal("a partial read passed for a full one")
	}
	f.pve["/cluster/resources?type=node"] = nodes
	back := f.now.Add(5 * time.Hour)
	cond := f.look(5*time.Hour, RemediationHeldCondition)
	if cond == nil || cond.Reason != HeldNodeRecovering {
		t.Fatalf("condition %+v", cond)
	}
	for _, name := range []string{heldSecond, "web-md-0"} {
		if got := f.machine(name).Annotations[HoldUntilAnnotation]; got != back.Add(defaultCeiling).Format(time.RFC3339) {
			t.Errorf("%s held until %q", name, got)
		}
	}
	if f.held(heldThird) {
		t.Error("a Ready node's machine is still held")
	}
	f.nodeReady(heldSecond)
	f.look(time.Minute, RemediationHeldCondition)
	if f.held(heldSecond) {
		t.Error("still held once Ready")
	}
	if got := f.machine(heldFirst).Annotations[clusterv1.MachineSkipRemediationAnnotation]; got != "mine" {
		t.Errorf("a person's own skip became %q", got)
	}
}

func TestAnAwayClusterTakesOneWorkerAndAGoneOneOnlyAsksItsOwnLocation(t *testing.T) {
	t.Parallel()
	kube := routeFixture(t, "", "berlin")
	away := &clusterv1.Cluster{}
	if err := kube.Get(t.Context(), reqFor("on-berlin").NamespacedName, away); err != nil {
		t.Fatal(err)
	}
	away.Status.Conditions = []metav1.Condition{{
		Type: RemediationHeldCondition, Status: metav1.ConditionTrue, Reason: HeldLocationUnreachable,
		Message: "away", LastTransitionTime: metav1.Now(),
	}}
	if err := kube.Update(t.Context(), away); err != nil {
		t.Fatal(err)
	}
	seen := &visits{hang: make(chan struct{})}
	route, installations := routedTo(kube, seen)
	if _, err := installations.Of(t.Context(), "berlin"); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = route.Reconcile(t.Context(), reqFor("on-berlin"))
	}()
	r, ok := route.(*locationRoute)
	if !ok {
		t.Fatal("not a route")
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		busy := r.busy["berlin"]
		r.mu.Unlock()
		if busy == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never busy")
		}
	}
	result, err := route.Reconcile(t.Context(), reqFor("on-berlin"))
	if err != nil || result.RequeueAfter != locationBusyAgain {
		t.Fatalf("a second on the away location: %+v %v", result, err)
	}
	close(seen.hang)
	<-done
	local := reqFor("on-")
	if _, err = route.Reconcile(t.Context(), local); err != nil {
		t.Fatal(err)
	}
	c := &clusterv1.Cluster{}
	if err = kube.Get(t.Context(), local.NamespacedName, c); err != nil {
		t.Fatal(err)
	}
	if err = kube.Delete(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	seen.taken()
	if _, err = route.Reconcile(t.Context(), local); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seen.taken(), ", "); got != "local team-a/on-" {
		t.Errorf("a gone cluster of the first reached %q", got)
	}
}

func TestAnAddedLocationRefusesAStorageOutsideItsList(t *testing.T) {
	t.Parallel()
	h, _ := hooksFor(t, locationObject("berlin", "https://192.0.2.9:8006", nil))
	err := h.refusal(t.Context(), onLocation(t, "berlin", "scratch", "vmbr1"), &clusterv1.ClusterClass{})
	if err == nil || !strings.Contains(err.Error(), "storage scratch is not in the storages of location berlin (ceph)") {
		t.Errorf("BeforeClusterCreate's checks let an unlisted storage through: %v", err)
	}
	if err = h.checkLocationStorage(t.Context(), onLocation(t, "berlin", "ceph", "vmbr1")); err != nil {
		t.Errorf("a listed storage was refused: %v", err)
	}
}

func TestARemovedTokenStopsTheLocationsLoops(t *testing.T) {
	t.Parallel()
	kube := routeFixture(t)
	started, stopped := make(chan struct{}), make(chan struct{})
	s := &Installations{Reader: kube, Namespace: "kubehenge-system", Interval: time.Millisecond, Build: func(LocationAccess) (*Installation, error) {
		return &Installation{Loops: []manager.Runnable{manager.RunnableFunc(func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil
		})}}, nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- s.Start(ctx) }()
	wait := func(c chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatal(what)
		}
	}
	wait(started, "the loops never started")
	if err := kube.Delete(t.Context(), locationSecret("berlin", berlinToken)); err != nil {
		t.Fatal(err)
	}
	wait(stopped, "the loops kept the removed token")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
