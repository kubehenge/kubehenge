package provisioner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// fakeTalos records what the upgrader and the restorer do on each node through the Talos API. Its
// nodes run etcd until wiped, boot again at once, and wait in Preparing until one of them is
// bootstrapped, which the others then join.
type fakeTalos struct {
	mu        sync.Mutex
	installed map[string]string
	rebooted  []string
	// rebootFails, when set, gives the error of each reboot, which nil lets through.
	rebootFails func() error
	installErr  error
	// installing, when set, runs in place of each install, as a node that is slow or goes away.
	installing func(ctx context.Context) error

	// calls are the restore's calls, "<address> <call>".
	calls    []string
	boots    map[string]int
	wiped    map[string]bool
	uploaded map[string][]byte
	// down are the nodes whose API does not answer. fail decides which calls fail.
	down map[string]bool
	fail func(address, call string) error
	// etcd are the members the nodes report by address, where a node reports a healthy voter of its
	// own otherwise. listed is the member list every node answers with.
	etcd   map[string]EtcdMember
	listed []EtcdListed
	// starting, when set, is the state etcd reads in place of a healthy Running once bootstrapped,
	// given the node's bootstraps so far.
	starting   func(bootstraps int) (string, bool)
	bootstraps map[string]int
	// pullFailed are the nodes whose etcd reads Failed once wiped, as after its image pull failed,
	// until bootstrapped or rebooted.
	pullFailed map[string]bool
	// service is the etcd a node reports in place of the states above.
	service map[string]TalosService
	// kubelet is the kubelet a node reports, a running one where a node has none.
	kubelet map[string]TalosService
}

// fakePullFailure is the last event of a fake etcd that reads Failed.
const fakePullFailure = "Failed to run pre stage: failed to pull image \"registry.k8s.io/etcd\": signature not found"

// call records a restore's call, and fails it as the fake is told to.
func (f *fakeTalos) call(address, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down[address] {
		return fmt.Errorf("%w: connection refused", errTalosNotReady)
	}
	f.calls = append(f.calls, address+" "+name)
	if f.fail != nil {
		return f.fail(address, name)
	}
	return nil
}

func (f *fakeTalos) restoreCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool {
		return strings.HasSuffix(c, " boot") || strings.HasSuffix(c, " etcd") || strings.HasSuffix(c, " kubelet")
	})
}

//nolint:ireturn // a TalosDialer
func (f *fakeTalos) dial(_ context.Context, raw []byte, address string) (TalosNode, error) {
	if string(raw) != "talosconfig of web" {
		return nil, errors.New("dialled with another cluster's talosconfig")
	}
	return &fakeTalosNode{f: f, address: address}, nil
}

type fakeTalosNode struct {
	f       *fakeTalos
	address string
}

func (n *fakeTalosNode) Install(ctx context.Context, image string) error {
	n.f.mu.Lock()
	installing := n.f.installing
	n.f.mu.Unlock()
	if installing != nil {
		return installing(ctx)
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if n.f.installErr != nil {
		return n.f.installErr
	}
	if n.f.installed == nil {
		n.f.installed = map[string]string{}
	}
	n.f.installed[n.address] = image
	return nil
}

func (n *fakeTalosNode) Reboot(context.Context) error {
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if n.f.rebootFails != nil {
		if err := n.f.rebootFails(); err != nil {
			return err
		}
	}
	n.f.rebooted = append(n.f.rebooted, n.address)
	return nil
}

func (n *fakeTalosNode) EtcdSnapshot(context.Context) (io.ReadCloser, string, error) {
	if err := n.f.call(n.address, "snapshot"); err != nil {
		return nil, "", err
	}
	return io.NopCloser(strings.NewReader("snapshot")), "3.6.5", nil
}

func (n *fakeTalosNode) BootID(context.Context) (string, error) {
	if err := n.f.call(n.address, "boot"); err != nil {
		return "", err
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	return strconv.Itoa(n.f.boots[n.address]), nil
}

func (n *fakeTalosNode) WipeEtcd(context.Context) error {
	if err := n.f.call(n.address, "wipe"); err != nil {
		return err
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if n.f.boots == nil {
		n.f.boots, n.f.wiped = map[string]int{}, map[string]bool{}
	}
	n.f.boots[n.address]++
	n.f.wiped[n.address] = true
	delete(n.f.uploaded, n.address)
	return nil
}

func (n *fakeTalosNode) Service(_ context.Context, name string) (TalosService, error) {
	if err := n.f.call(n.address, name); err != nil {
		return TalosService{}, err
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if name == talosServiceKubelet {
		if s, ok := n.f.kubelet[n.address]; ok {
			return s, nil
		}
		return TalosService{State: talosEtcdRunning, Healthy: true}, nil
	}
	if s, ok := n.f.service[n.address]; ok {
		return s, nil
	}
	etcd := TalosService{State: talosEtcdRunning, Healthy: true}
	switch {
	case n.f.wiped[n.address] && n.f.pullFailed[n.address] && !slices.Contains(n.f.rebooted, n.address):
		etcd = TalosService{State: talosEtcdFailed}
	case n.f.wiped[n.address] && len(n.f.bootstraps) == 0:
		etcd = TalosService{State: talosEtcdPreparing}
	case n.f.wiped[n.address]:
	case n.f.starting != nil:
		etcd.State, etcd.Healthy = n.f.starting(n.f.bootstraps[n.address])
	}
	if etcd.State == talosEtcdFailed {
		etcd.Event = fakePullFailure
	}
	return etcd, nil
}

func (n *fakeTalosNode) UploadEtcdSnapshot(_ context.Context, snapshot io.Reader) error {
	data, err := io.ReadAll(snapshot)
	if err != nil {
		return err
	}
	if err := n.f.call(n.address, "upload"); err != nil {
		return err
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if n.f.uploaded == nil {
		n.f.uploaded = map[string][]byte{}
	}
	n.f.uploaded[n.address] = data
	return nil
}

func (n *fakeTalosNode) BootstrapRecovered(context.Context) error {
	if err := n.f.call(n.address, "bootstrap"); err != nil {
		return err
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if n.f.uploaded[n.address] == nil {
		return errors.New("no snapshot uploaded")
	}
	if n.f.bootstraps == nil {
		n.f.bootstraps = map[string]int{}
	}
	n.f.bootstraps[n.address]++
	n.f.wiped[n.address] = false
	return nil
}

func (n *fakeTalosNode) Bootstrap(context.Context) error {
	return n.f.call(n.address, "plain bootstrap")
}

func (n *fakeTalosNode) EtcdMember(context.Context) (EtcdMember, error) {
	if err := n.f.call(n.address, "member"); err != nil {
		return EtcdMember{}, err
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if m, ok := n.f.etcd[n.address]; ok {
		return m, nil
	}
	return EtcdMember{ID: fakeMemberID(n.address)}, nil
}

func (n *fakeTalosNode) EtcdMembers(context.Context) ([]EtcdListed, error) {
	if err := n.f.call(n.address, "members"); err != nil {
		return nil, err
	}
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	return slices.Clone(n.f.listed), nil
}

func (n *fakeTalosNode) EtcdDefragment(context.Context) error {
	return n.f.call(n.address, "defrag")
}

func (n *fakeTalosNode) EtcdDisarm(context.Context) error {
	return n.f.call(n.address, "disarm")
}

// fakeMemberID is the etcd ID the fake gives the member on a node that was told nothing of its own.
func fakeMemberID(address string) uint64 {
	var id uint64 = 1
	for _, b := range []byte(address) {
		id = id*31 + uint64(b)
	}
	return id
}

func (*fakeTalosNode) Close() error { return nil }

// fakeDrainer records the drains and uncordons it is asked for. A test sets drainFn to act as the
// drain does, and shortFn to answer which StatefulSets are short on its n-th look.
type fakeDrainer struct {
	mu                  sync.Mutex
	drained, uncordoned []string
	timeouts            []time.Duration
	drainFn             func(o DrainOptions) error
	shortFn             func(look int) []string
	looks               int
}

func (d *fakeDrainer) Drain(_ context.Context, _ *clusterv1.Cluster, node string, o DrainOptions) error {
	d.mu.Lock()
	d.drained = append(d.drained, node)
	d.timeouts = append(d.timeouts, o.Timeout)
	fn := d.drainFn
	d.mu.Unlock()
	if fn != nil {
		return fn(o)
	}
	return nil
}

func (d *fakeDrainer) ShortStatefulSets(context.Context, *clusterv1.Cluster, string) ([]string, error) {
	d.mu.Lock()
	d.looks++
	look, fn := d.looks, d.shortFn
	d.mu.Unlock()
	if fn == nil {
		return nil, nil
	}
	return fn(look), nil
}

func (d *fakeDrainer) Uncordon(_ context.Context, _ *clusterv1.Cluster, node string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.uncordoned = append(d.uncordoned, node)
	return nil
}

type fakeTalosImages []string

func (fakeTalosImages) TalosInstaller(_ context.Context, version string) (string, error) {
	return "factory.talos.dev/nocloud-installer/abc:" + version, nil
}

func (f fakeTalosImages) TalosReleases(context.Context) ([]string, error) { return f, nil }

func talosCluster(name, talos string) *clusterv1.Cluster {
	c := settledCluster(name, "v1.36.5", map[string]string{TalosVersionVariable: `"` + talos + `"`})
	c.Spec.Topology.ClassRef.Name = ClassPrefix + "talos"
	c.Annotations = map[string]string{}
	return c
}

// talosMachine is a Ready machine of cluster web on a Talos release. Those named web-cp-* are of
// the control plane.
func talosMachine(name, address, release string) *clusterv1.Machine {
	m := &clusterv1.Machine{
		Namespace: "clusters", Name: name,
		Labels: map[string]string{clusterv1.ClusterNameLabel: "web"},
		Status: clusterv1.MachineStatus{
			NodeRef:    clusterv1.MachineNodeReference{Name: name},
			NodeInfo:   &corev1.NodeSystemInfo{OSImage: "Talos (" + release + ")"},
			Addresses:  clusterv1.MachineAddresses{{Type: clusterv1.MachineInternalIP, Address: address}},
			Conditions: []metav1.Condition{{Type: clusterv1.MachineNodeReadyCondition, Status: metav1.ConditionTrue}},
		},
	}
	if strings.HasPrefix(name, "web-cp-") {
		m.Labels[clusterv1.MachineControlPlaneLabel] = ""
	}
	return m
}

// talosRig is a TalosUpgrader over a fake API server, Talos API and drainer, on a clock the test
// moves.
type talosRig struct {
	u       *TalosUpgrader
	kube    client.Client
	talos   *fakeTalos
	drainer *fakeDrainer
	events  *events.FakeRecorder
	now     time.Time
}

// drainEvents are the TalosDrained and TalosDrain events recorded so far.
func (r *talosRig) drainEvents() []string {
	var got []string
	for {
		select {
		case e := <-r.events.Events:
			if strings.Contains(e, " TalosDrain") {
				got = append(got, e)
			}
		default:
			return got
		}
	}
}

func newTalosRig(t *testing.T, objects ...client.Object) *talosRig {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clusterv1.AddToScheme, clientgoscheme.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	secret := &corev1.Secret{Namespace: "clusters", Name: TalosconfigSecret("web"), Data: map[string][]byte{TalosconfigKey: []byte("talosconfig of web")}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objects, secret)...).Build()
	r := &talosRig{kube: kube, talos: &fakeTalos{}, drainer: &fakeDrainer{}, now: day(10), events: events.NewFakeRecorder(50)}
	r.u = &TalosUpgrader{
		Client: kube, Reader: kube, ClassNamespace: "kubehenge-system",
		Images: fakeTalosImages{"v1.13.9", "v1.13.12", "v1.14.4"}, Dial: r.talos.dial, Nodes: r.drainer,
		Now: func() time.Time { return r.now }, MachineCheck: 10 * time.Millisecond, WaitInterval: time.Millisecond, Events: r.events,
	}
	return r
}

// run looks at every cluster once, waits for the upgrades it starts, and returns cluster web.
func (r *talosRig) run(t *testing.T) *clusterv1.Cluster {
	t.Helper()
	var running sync.WaitGroup
	r.u.RunOnce(context.Background(), &running)
	running.Wait()
	c := &clusterv1.Cluster{}
	if err := r.kube.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	return c
}

// setMachine reports a machine's node on a Talos release, Ready or not.
func (r *talosRig) setMachine(t *testing.T, name, release string, ready metav1.ConditionStatus) {
	t.Helper()
	m := &clusterv1.Machine{}
	if err := r.kube.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: name}, m); err != nil {
		t.Fatal(err)
	}
	m.Status.NodeInfo.OSImage = "Talos (" + release + ")"
	m.Status.Conditions = []metav1.Condition{{Type: clusterv1.MachineNodeReadyCondition, Status: ready}}
	if err := r.kube.Update(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func TestTalosUpgraderUpgradesOneNodeAtATimeControlPlaneFirst(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"),
		talosMachine("web-md-0", "192.0.2.20", "v1.14.3"),
		talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	c := r.run(t)
	p, ok := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation])
	if !ok || p.node != "web-cp-0" || p.release != "v1.14.4" || p.rebooted.IsZero() {
		t.Fatalf("upgrading %q", c.Annotations[TalosUpgradingAnnotation])
	}
	if r.talos.installed["192.0.2.10"] != "factory.talos.dev/nocloud-installer/abc:v1.14.4" || len(r.talos.installed) != 1 ||
		!slices.Equal(r.talos.rebooted, []string{"192.0.2.10"}) || !slices.Equal(r.drainer.drained, []string{"web-cp-0"}) {
		t.Fatalf("installed %v, rebooted %v, drained %v", r.talos.installed, r.talos.rebooted, r.drainer.drained)
	}
	if got := r.drainEvents(); len(got) != 1 || got[0] != "Normal TalosDrained node web-cp-0 drained before its reboot" {
		t.Fatalf("drain events %q", got)
	}
	// Until the node is back on the release, nothing else starts.
	r.now = r.now.Add(time.Minute)
	r.setMachine(t, "web-cp-0", "v1.14.3", metav1.ConditionFalse)
	if c = r.run(t); c.Annotations[TalosUpgradingAnnotation] == "" || len(r.talos.rebooted) != 1 {
		t.Fatalf("moved on early: %v", c.Annotations)
	}
	r.setMachine(t, "web-cp-0", "v1.14.4", metav1.ConditionTrue)
	c = r.run(t)
	if _, upgrading := c.Annotations[TalosUpgradingAnnotation]; upgrading ||
		!strings.HasPrefix(c.Annotations[TalosUpgradedAnnotation], "web-cp-0 to v1.14.4 at ") ||
		!slices.Equal(r.drainer.uncordoned, []string{"web-cp-0"}) {
		t.Fatalf("after the node came back: %v, uncordoned %v", c.Annotations, r.drainer.uncordoned)
	}
	c = r.run(t)
	if p, _ := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation]); p.node != "web-md-0" {
		t.Fatalf("the worker next: %v", c.Annotations)
	}
}

// The reboot is recorded only after it was sent, so a restart between the two runs the step again
// instead of waiting for a node that never rebooted.
func TestTalosUpgraderRecordsTheRebootAfterSendingIt(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.talos.rebootFails = func() error {
		c := &clusterv1.Cluster{}
		if err := r.kube.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: "web"}, c); err != nil {
			return err
		}
		if p, _ := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation]); !p.rebooted.IsZero() {
			return errors.New("the reboot was recorded before it was sent")
		}
		return nil
	}
	c := r.run(t)
	if p, _ := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation]); p.rebooted.IsZero() || len(r.talos.rebooted) != 1 {
		t.Fatalf("after the reboot: %v, rebooted %v", c.Annotations, r.talos.rebooted)
	}
}

func TestTalosUpgraderStepsThroughEachMinor(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.12.6"))
	c := r.run(t)
	if p, _ := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation]); p.release != "v1.13.12" ||
		r.talos.installed["192.0.2.10"] != "factory.talos.dev/nocloud-installer/abc:v1.13.12" {
		t.Fatalf("upgrading %q, installed %v", c.Annotations[TalosUpgradingAnnotation], r.talos.installed)
	}
}

func TestTalosUpgraderStopsAtAFailure(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.talos.installErr = errors.New("no space left on device")
	c := r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "no space left on device") || len(r.talos.rebooted) != 0 {
		t.Fatalf("annotations %v, rebooted %v", c.Annotations, r.talos.rebooted)
	}
	r.talos.installErr = nil
	if c = r.run(t); c.Annotations[TalosUpgradingAnnotation] != "" {
		t.Fatalf("tried again by itself: %v", c.Annotations)
	}
}

func TestTalosUpgraderTakesARollbackForAFailure(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.run(t)
	r.now = r.now.Add(talosBootTimeout + time.Minute)
	c := r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "came back on Talos v1.14.3") ||
		c.Annotations[TalosUpgradingAnnotation] != "" || !slices.Equal(r.drainer.uncordoned, []string{"web-cp-0"}) {
		t.Fatalf("annotations %v, uncordoned %v", c.Annotations, r.drainer.uncordoned)
	}
}

func TestTalosUpgraderCarriesOnAfterARestart(t *testing.T) {
	t.Parallel()
	c := talosCluster("web", "v1.14.4")
	c.Annotations[TalosUpgradingAnnotation] = "web-cp-0 to v1.14.4 since " + day(9).Format(time.RFC3339)
	// Not settled any more: the step under way goes on all the same.
	c.Status.Conditions = nil
	r := newTalosRig(t, c, talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.run(t)
	if !slices.Equal(r.talos.rebooted, []string{"192.0.2.10"}) {
		t.Fatalf("rebooted %v", r.talos.rebooted)
	}
}

func TestTalosUpgraderLeavesOtherClustersAlone(t *testing.T) {
	t.Parallel()
	rke2 := settledCluster("web", "v1.36.5+rke2r1", nil)
	r := newTalosRig(t, rke2, talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.run(t)
	if len(r.talos.installed) != 0 {
		t.Fatalf("installed %v", r.talos.installed)
	}
}

// A node whose machine the cluster deletes while it installs, as when it scales down onto the
// node, takes its upgrade with it rather than failing it after the install's whole deadline.
func TestTalosUpgraderAbandonsANodeWhoseMachineGoes(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]bool{"deleted": false, "being deleted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := talosMachine("web-md-0", "192.0.2.20", "v1.14.3")
			if held {
				m.Finalizers = []string{"machine.cluster.x-k8s.io"}
			}
			r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.4"), m)
			r.talos.installing = func(ctx context.Context) error {
				if err := r.kube.Delete(ctx, m.DeepCopy()); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			}
			c := r.run(t)
			if _, upgrading := c.Annotations[TalosUpgradingAnnotation]; upgrading || c.Annotations[TalosUpgradeFailedAnnotation] != "" || len(r.talos.rebooted) != 0 {
				t.Fatalf("annotations %v, rebooted %v", c.Annotations, r.talos.rebooted)
			}
			// The machine still being deleted is passed over.
			r.talos.installing = nil
			if c = r.run(t); c.Annotations[TalosUpgradingAnnotation] != "" || len(r.talos.installed) != 0 {
				t.Fatalf("started on a machine being deleted: %v, installed %v", c.Annotations, r.talos.installed)
			}
		})
	}
}

func TestTalosUpgraderTriesATransientInstallAgain(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.talos.installErr = fmt.Errorf("192.0.2.10: pulling: %w", errTalosStalled)
	c := r.run(t)
	p, _ := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation])
	if p.tries != 1 || c.Annotations[TalosUpgradeFailedAnnotation] != "" {
		t.Fatalf("after one stalled install: %v", c.Annotations)
	}
	// Not before its wait.
	r.talos.installErr = nil
	r.run(t)
	if len(r.talos.installed) != 0 {
		t.Fatalf("tried again at once: %v", r.talos.installed)
	}
	r.now = r.now.Add(talosRetryAfter)
	r.run(t)
	if len(r.talos.installed) != 1 || !slices.Equal(r.talos.rebooted, []string{"192.0.2.10"}) {
		t.Fatalf("installed %v, rebooted %v", r.talos.installed, r.talos.rebooted)
	}
}

// A registry that drops the connection while the node pulls the installer leaves the upgrade
// waiting for its next try, not failed.
func TestTalosUpgraderTriesAPullTheRegistryBrokeOffAgain(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.talos.installErr = &talosPullError{fmt.Errorf("192.0.2.10: pulling %s: %w", testInstaller,
		status.Error(codes.Unknown, "failed to copy: read: connection reset by peer"))}
	c := r.run(t)
	p, _ := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation])
	if p.tries != 1 || c.Annotations[TalosUpgradeFailedAnnotation] != "" {
		t.Fatalf("after a reset pull: %v", c.Annotations)
	}
	r.talos.installErr = nil
	r.now = r.now.Add(talosRetryAfter)
	r.run(t)
	if len(r.talos.installed) != 1 || !slices.Equal(r.talos.rebooted, []string{"192.0.2.10"}) {
		t.Fatalf("installed %v, rebooted %v", r.talos.installed, r.talos.rebooted)
	}
}

func TestTalosUpgraderFailsAfterTheLastTry(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.talos.installErr = status.Error(codes.Unavailable, "connection refused")
	var c *clusterv1.Cluster
	for range talosInstallTries {
		c = r.run(t)
		r.now = r.now.Add(talosRetryAfter << talosInstallTries)
	}
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "connection refused") || c.Annotations[TalosUpgradingAnnotation] != "" {
		t.Fatalf("after %d tries: %v", talosInstallTries, c.Annotations)
	}
}

// flakyImages fails its first fails installer lookups.
type flakyImages struct {
	fakeTalosImages

	fails *int
}

func (f flakyImages) TalosInstaller(ctx context.Context, version string) (string, error) {
	if *f.fails > 0 {
		*f.fails--
		return "", errors.New("image factory unreachable")
	}
	return f.fakeTalosImages.TalosInstaller(ctx, version)
}

func TestTalosUpgraderFailsWhenTheInstallerIsNeverFound(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	fails := 1000
	r.u.Images = flakyImages{fakeTalosImages{"v1.14.4"}, &fails}
	var c *clusterv1.Cluster
	for range talosInstallTries {
		c = r.run(t)
		r.now = r.now.Add(talosRetryAfter << talosInstallTries)
	}
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "image factory unreachable") || c.Annotations[TalosUpgradingAnnotation] != "" {
		t.Fatalf("after %d tries: %v", talosInstallTries, c.Annotations)
	}
	var failed bool
	for len(r.events.Events) > 0 {
		failed = failed || strings.Contains(<-r.events.Events, "TalosUpgradeFailed")
	}
	if !failed {
		t.Error("no TalosUpgradeFailed event")
	}
}

func TestTalosUpgraderRetriesAnInstallerLookup(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	fails := 1
	r.u.Images = flakyImages{fakeTalosImages{"v1.14.4"}, &fails}
	c := r.run(t)
	if _, failed := c.Annotations[TalosUpgradeFailedAnnotation]; failed || len(r.talos.installed) != 0 || !strings.Contains(c.Annotations[TalosUpgradingAnnotation], ", try 2") {
		t.Fatalf("after one failure: %v", c.Annotations)
	}
	r.now = r.now.Add(talosRetryAfter << talosInstallTries)
	c = r.run(t)
	if _, failed := c.Annotations[TalosUpgradeFailedAnnotation]; failed || len(r.talos.installed) != 1 {
		t.Fatalf("after the retry: %v, installed %v", c.Annotations, r.talos.installed)
	}
}

func TestStallGuardEndsAStalledInstall(t *testing.T) {
	t.Parallel()
	silent, _, stopSilent := stallGuard(context.Background(), time.Millisecond)
	defer stopSilent()
	<-silent.Done()
	if !errors.Is(context.Cause(silent), errTalosStalled) {
		t.Fatalf("a silent node ended with %v", context.Cause(silent))
	}
	done, _, stop := stallGuard(context.Background(), time.Hour)
	stop()
	if errors.Is(context.Cause(done), errTalosStalled) {
		t.Fatal("an install that ended reads as stalled")
	}
}

func TestTalosProgressReadsAsWritten(t *testing.T) {
	t.Parallel()
	p := talosProgress{node: "web-cp-0", release: "v1.14.4", since: day(1), tries: 2, rebooted: day(2)}
	got, ok := parseTalosProgress(p.String())
	if !ok || got.node != p.node || got.release != p.release || !got.since.Equal(p.since) || got.tries != p.tries || !got.rebooted.Equal(p.rebooted) {
		t.Fatalf("%q read as %+v", p.String(), got)
	}
	if _, ok := parseTalosProgress("web-cp-0 to 1.14 since yesterday"); ok {
		t.Error("read a malformed one")
	}
}

// After a node's upgrade, the DaemonSets' pods its shutdown rejected go, and nothing else does.
func TestClearRejectedDaemonPods(t *testing.T) {
	t.Parallel()
	pod := func(name, node, kind string, phase corev1.PodPhase) *corev1.Pod {
		p := &corev1.Pod{
			Namespace: "istio-node", Name: name,
			Spec:   corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{Phase: phase},
		}
		if kind != "" {
			yes := true
			p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: "owner", UID: "u", Controller: &yes}}
		}
		return p
	}
	cs := kubefake.NewClientset(
		pod("ztunnel-rejected-1", "web-w-1", "DaemonSet", corev1.PodFailed),
		pod("ztunnel-rejected-2", "web-w-1", "DaemonSet", corev1.PodFailed),
		pod("ztunnel-running", "web-w-1", "DaemonSet", corev1.PodRunning),
		pod("job-failed", "web-w-1", "Job", corev1.PodFailed),
		pod("bare-failed", "web-w-1", "", corev1.PodFailed),
		pod("ztunnel-elsewhere", "web-w-2", "DaemonSet", corev1.PodFailed),
	)
	if err := clearRejectedDaemonPods(t.Context(), cs, "web-w-1"); err != nil {
		t.Fatal(err)
	}
	pods, err := cs.CoreV1().Pods("istio-node").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	left := make([]string, 0, len(pods.Items))
	for _, p := range pods.Items {
		left = append(left, p.Name)
	}
	slices.Sort(left)
	if want := []string{"bare-failed", "job-failed", "ztunnel-elsewhere", "ztunnel-running"}; !slices.Equal(left, want) {
		t.Errorf("left %v, want %v", left, want)
	}
}
