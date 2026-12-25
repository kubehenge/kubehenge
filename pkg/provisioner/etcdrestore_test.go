package provisioner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// The steps a restore runs, told apart by what their scripts do.
const (
	stepPing     = "ping"
	stepFetch    = "fetch"
	stepStop     = "stop"
	stepRestore  = "restore"
	stepReset    = "reset"
	stepStart    = "start"
	stepStartAs  = "start as it was"
	stepRestored = "restored?"
	stepClean    = "clean"
	stepHold     = "hold"
)

func stepOf(script string) string {
	switch {
	case script == "true\n":
		return stepPing
	case strings.Contains(script, "stays stopped"):
		return stepHold
	case strings.Contains(script, "openssl enc -d"):
		return stepFetch
	case strings.Contains(script, "systemctl stop"), strings.Contains(script, "the control plane is stopped"):
		return stepStop
	case strings.Contains(script, "reset etcd to this server alone") || strings.Contains(script, `cp "$data/member/snap/db"`):
		return stepReset
	case strings.Contains(script, "--cluster-reset"):
		return stepRestore
	case strings.Contains(script, "wait_for 600 ready"):
		return stepStart
	case strings.Contains(script, "started the control plane"):
		return stepStartAs
	case strings.Contains(script, `test -e "$work/restored"`):
		return stepRestored
	case strings.Contains(script, `rm -rf "$work"`):
		return stepClean
	}
	return "unknown"
}

// fakeGuests runs nothing and records what it was asked to run where. fail decides which runs fail.
type fakeGuests struct {
	mu  sync.Mutex
	off map[int64]bool
	// destroyed are VMs that Proxmox VE no longer lists.
	destroyed map[int64]bool
	ran       []string
	fail      func(vmid int64, step string) error
	// seen checks a script as it runs.
	seen func(vmid int64, step, script string)
}

func (g *fakeGuests) Running(_ context.Context, vmid int64) (bool, error) {
	if g.destroyed[vmid] {
		return false, fmt.Errorf("VM %d %w", vmid, ErrVMNotListed)
	}
	return !g.off[vmid], nil
}

func (g *fakeGuests) Run(_ context.Context, vmid int64, script string, _ time.Duration) (string, error) {
	step := stepOf(script)
	g.mu.Lock()
	g.ran = append(g.ran, fmt.Sprintf("%d %s", vmid, step))
	g.mu.Unlock()
	if g.seen != nil {
		g.seen(vmid, step, script)
	}
	if g.fail != nil {
		if err := g.fail(vmid, step); err != nil {
			return "it failed", err
		}
	}
	return "done", nil
}

func (g *fakeGuests) runs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.ran)
}

// fakeAPIs is a cluster's API server that does not answer on the cluster's address the first down
// times it is asked.
type fakeAPIs struct {
	mu    sync.Mutex
	down  int
	asked int
	// seen checks the restore as the cluster is asked.
	seen func()
}

func (a *fakeAPIs) Ready(context.Context, *clusterv1.Cluster) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked++
	if a.seen != nil {
		a.seen()
	}
	if a.asked <= a.down {
		return errors.New("dial tcp 10.0.0.10:6443: connect: no route to host")
	}
	return nil
}

const restoreSnapshot = "20261021T060000Z-v1.37.1-rke2r1.db.age"

var restoreAsked = time.Date(2026, 10, 21, 11, 0, 0, 0, time.UTC)

type restoreFixture struct {
	*etcdFixture

	guests *fakeGuests
	apis   *fakeAPIs
	// etcd is the cluster's etcd as it is, which the restore snapshots first.
	etcd   *fakeEtcd
	data   []byte
	r      *EtcdRestorer
	events *events.FakeRecorder
}

// event is the one event the restore reported, or empty.
func (f *restoreFixture) event() string {
	select {
	case e := <-f.events.Events:
		return e
	default:
		return ""
	}
}

// newRestoreFixture is web with three control-plane VMs, 101 to 103, a snapshot of its own in the
// target, and a restore from it asked for.
func newRestoreFixture(t *testing.T, change func(*clusterv1.Cluster)) *restoreFixture {
	t.Helper()
	c := etcdCluster(`{"enabled":true,"target":"store"}`)
	metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreAnnotation,
		fmt.Sprintf(`{"snapshot":%q,"target":"store","by":"root@pam","at":%q}`, restoreSnapshot, restoreAsked.Format(time.RFC3339)))
	if change != nil {
		change(c)
	}
	objs := make([]client.Object, 0, 8)
	objs = append(objs, c, &corev1.Secret{
		Namespace: "team-a", Name: TalosconfigSecret("web"), Data: map[string][]byte{TalosconfigKey: []byte("talosconfig of web")},
	})
	for i := range 3 {
		m, pm := controlPlane(fmt.Sprintf("web-cp-%d", i), int64(101+i), fmt.Sprintf("pve%d", i+1))
		m.Status.Addresses = clusterv1.MachineAddresses{{Type: clusterv1.MachineInternalIP, Address: fmt.Sprintf("10.0.0.%d", 11+i)}}
		objs = append(objs, m, pm)
	}
	f := &restoreFixture{etcdFixture: newEtcdFixture(t, objs...), guests: &fakeGuests{off: map[int64]bool{}}, apis: &fakeAPIs{}}
	keys, err := clusterKeys(context.Background(), f.kube, c, true)
	if err != nil {
		t.Fatal(err)
	}
	f.data = etcdTestSnapshot(t)
	f.putSnapshot(restoreSnapshot, string(keys.Data[BackupKeysKeyEtcd]), "v1.37.1+rke2r1")
	f.etcd = &fakeEtcd{data: etcdData(32 << 10)}
	f.events = events.NewFakeRecorder(10)
	f.r = &EtcdRestorer{
		Client: f.kube, Reader: f.kube, ClassNamespace: "kubehenge-system", Targets: f.targets, Etcd: f.etcd, Guests: f.guests,
		APIs: f.apis, Now: func() time.Time { return etcdNow }, Events: f.events, ScratchDir: t.TempDir(),
	}
	return f
}

// putSnapshot stores the fixture's data as a snapshot, as the snapshotter does.
func (f *restoreFixture) putSnapshot(name, identity, version string) {
	f.t.Helper()
	id, err := age.ParseHybridIdentity(identity)
	if err != nil {
		f.t.Fatal(err)
	}
	body := seal(bytes.NewReader(f.data), id.Recipient())
	if _, err = f.store.Put(context.Background(), snapshotFolder+"/"+name, body, nil); err != nil {
		f.t.Fatal(err)
	}
	sum, size, err := body.finish()
	if err != nil {
		f.t.Fatal(err)
	}
	metadata := map[string]string{
		SnapshotMetaSHA256: sum, SnapshotMetaSize: strconv.FormatInt(size, 10),
		SnapshotMetaDistribution: string(distributionOf(f.cluster())), SnapshotMetaKubernetes: version,
	}
	f.putInfo(snapshotFolder+"/"+name, metadata)
}

// putInfo writes the record beside a snapshot, as the snapshotter does.
func (f *restoreFixture) putInfo(key string, metadata map[string]string) {
	f.t.Helper()
	record, err := json.Marshal(metadata)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err = f.store.Put(context.Background(), key+EtcdSnapshotInfoSuffix, bytes.NewReader(record), nil); err != nil {
		f.t.Fatal(err)
	}
}

// info reads the record beside a snapshot.
func (f *restoreFixture) info(key string) map[string]string {
	f.t.Helper()
	var metadata map[string]string
	if err := json.Unmarshal(f.store.objects[key+EtcdSnapshotInfoSuffix].data, &metadata); err != nil {
		f.t.Fatal(err)
	}
	return metadata
}

func (f *restoreFixture) reconcile() {
	f.t.Helper()
	if _, err := f.r.Reconcile(context.Background(), ctrl.Request{Namespace: "team-a", Name: "web"}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *restoreFixture) status() EtcdRestoreStatus {
	f.t.Helper()
	c := f.cluster()
	if RestoreInProgress(c) {
		f.t.Error("the request is still there")
	}
	if c.Spec.Paused != nil {
		f.t.Errorf("the cluster is left paused: %v", *c.Spec.Paused)
	}
	st, ok := EtcdRestoreStatusOf(c)
	if !ok || st.Finished == nil {
		f.t.Fatalf("status %+v", st)
	}
	return st
}

// deleting lists the control-plane machines being deleted.
func (f *restoreFixture) deleting() []string {
	f.t.Helper()
	var machines clusterv1.MachineList
	if err := f.kube.List(context.Background(), &machines); err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for i := range machines.Items {
		if !machines.Items[i].DeletionTimestamp.IsZero() {
			out = append(out, machines.Items[i].Name)
		}
	}
	slices.Sort(out)
	return out
}

func (f *restoreFixture) transcoded() []string {
	var out []string
	for _, k := range f.store.keys() {
		if strings.Contains(k, "/"+restoreObjectFolder+"/") {
			out = append(out, k)
		}
	}
	return out
}

var (
	passwordLine = regexp.MustCompile(`(?m)^password='([^']+)'$`)
	sha256Line   = regexp.MustCompile(`(?m)^sha256='([0-9a-f]{64})'$`)
)

// fetched is the snapshot a fetch script downloads, decrypted, and the SHA-256 it checks it by.
func (f *restoreFixture) fetched(script string) ([]byte, string) {
	f.t.Helper()
	objects := f.transcoded()
	password, sum := passwordLine.FindStringSubmatch(script), sha256Line.FindStringSubmatch(script)
	if len(objects) != 1 || password == nil || sum == nil {
		f.t.Fatalf("transcoded %v, password %v, checksum %v", objects, password, sum)
	}
	plain, err := opensslOpen(f.store.objects[objects[0]].data, password[1])
	if err != nil {
		f.t.Fatalf("the transcoded snapshot does not decrypt: %v", err)
	}
	return plain, sum[1]
}

// checkBumpedForNode checks that plain is the fixture's snapshot with its revision moved on, ending
// with the checksum RKE2's and k3s's restore checks, and that the node checks it by sum.
func checkBumpedForNode(t *testing.T, plain []byte, sum string) {
	t.Helper()
	if whole := sha256.Sum256(plain); hex.EncodeToString(whole[:]) != sum {
		t.Errorf("the node checks the snapshot by %s, not its SHA-256", sum)
	}
	if len(plain) < sha256.Size {
		t.Fatalf("the snapshot has %d bytes", len(plain))
	}
	db, end := plain[:len(plain)-sha256.Size], plain[len(plain)-sha256.Size:]
	if got := sha256.Sum256(db); !bytes.Equal(got[:], end) {
		t.Error("the snapshot does not end with the checksum etcd's restore checks")
	}
	checkBumped(t, db)
}

// A restore pauses the cluster, has the first node fetch and check the snapshot, stops every
// control plane, restores on the first, starts it, and replaces the others.
func TestEtcdRestorerRestores(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	f.guests.seen = func(vmid int64, step, script string) {
		c := f.cluster()
		if step != stepPing && (c.Spec.Paused == nil || !*c.Spec.Paused) {
			t.Errorf("%s ran on %d with the cluster not paused", step, vmid)
		}
		if step != stepPing && f.etcd.calls.Load() != 1 {
			t.Errorf("%s ran on %d with etcd snapshotted %d times before", step, vmid, f.etcd.calls.Load())
		}
		if step != stepFetch {
			return
		}
		if !strings.Contains(script, "X-Amz-Expires=3600") {
			t.Errorf("the fetch has no link:\n%s", script)
		}
		// The store's certificate is signed by the target's own CA, which the node does not trust.
		if !strings.Contains(script, "\nca='-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n'\n") ||
			!strings.Contains(script, `trust=(--cacert "$work/store-ca.pem")`) {
			t.Errorf("the fetch does not trust the target's CA:\n%s", script)
		}
		plain, sum := f.fetched(script)
		checkBumpedForNode(t, plain, sum)
	}
	f.reconcile()

	want := []string{
		"101 ping", "102 ping", "103 ping", "101 fetch", "101 stop", "102 stop", "103 stop", "101 restore", "101 start",
	}
	if got := f.guests.runs(); !slices.Equal(got, want) {
		t.Errorf("ran %v, want %v", got, want)
	}
	st := f.status()
	if st.Phase != RestoreSucceeded || st.Machine != "web-cp-0" || !slices.Equal(st.Replaced, []string{"web-cp-1", "web-cp-2"}) || !st.Paused {
		t.Errorf("status %+v", st)
	}
	before := EtcdSnapshotName(etcdNow, "v1.37.1+rke2r1")
	if st.Before != before || st.NoBefore != "" {
		t.Errorf("etcd as it was is not named as %s: %+v", before, st)
	}
	if e := f.event(); !strings.Contains(e, "etcd as it was before is in snapshot "+before) {
		t.Errorf("the restore's event %q names no snapshot of etcd as it was", e)
	}
	stored, err := ListEtcdSnapshots(context.Background(), f.store, snapshotFolder)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(stored, func(s EtcdSnapshot) bool { return s.Name == before && isDigest(s.SHA256) }) {
		t.Errorf("etcd as it was is not in the target: %+v", stored)
	}
	if got := f.deleting(); !slices.Equal(got, []string{"web-cp-1", "web-cp-2"}) {
		t.Errorf("deleting %v", got)
	}
	if left := f.transcoded(); len(left) != 0 {
		t.Errorf("left %v in the target", left)
	}

	// The request taken away, the restore is not run again.
	f.reconcile()
	if got := len(f.guests.runs()); got != len(want) {
		t.Errorf("ran %d steps after the restore", got-len(want))
	}
}

// RKE2's and k3s's restore keeps the snapshot's revision, which the clients of the etcd from before
// have seen. Their node gets the snapshot with its revision moved on, and the controller keeps no
// copy. kubeadm's restore moves the revision on itself, so its node gets the snapshot as stored.
func TestEtcdRestoreMovesTheRevisionOn(t *testing.T) {
	t.Parallel()
	for _, d := range []templates.Distribution{templates.RKE2, templates.K3s, templates.Kubeadm} {
		t.Run(string(d), func(t *testing.T) {
			t.Parallel()
			f := newRestoreFixture(t, func(c *clusterv1.Cluster) { c.Spec.Topology.ClassRef.Name = ClassPrefix + string(d) })
			if d != templates.RKE2 {
				class := &clusterv1.ClusterClass{
					Name: ClassPrefix + string(d), Namespace: "kubehenge-system",
					Annotations: map[string]string{BackupTargetsAnnotation: testTargets},
				}
				if err := f.kube.Create(context.Background(), class); err != nil {
					t.Fatal(err)
				}
			}
			fetched := false
			f.guests.seen = func(_ int64, step, script string) {
				if step != stepFetch {
					return
				}
				fetched = true
				plain, sum := f.fetched(script)
				if d != templates.Kubeadm {
					checkBumpedForNode(t, plain, sum)
					return
				}
				stored := sha256.Sum256(f.data)
				if !bytes.Equal(plain, f.data) || sum != hex.EncodeToString(stored[:]) {
					t.Error("kubeadm's node does not get the snapshot as stored")
				}
			}
			f.reconcile()
			if st := f.status(); !fetched || st.Phase != RestoreSucceeded {
				t.Errorf("fetched %v, status %+v", fetched, st)
			}
			if left, _ := os.ReadDir(f.r.ScratchDir); len(left) != 0 {
				t.Errorf("left %v in the scratch directory", left)
			}
		})
	}
}

// A restore ends only once the cluster answers on its address, which follows the restored node's
// own API server by a few seconds, and only then are the other control planes replaced.
func TestEtcdRestorerWaitsForTheClusterToAnswer(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	f.r.poll = time.Millisecond
	f.apis.down = 2
	f.apis.seen = func() {
		if runs := f.guests.runs(); runs[len(runs)-1] != "101 start" {
			t.Errorf("the cluster was asked after %v", runs)
		}
		if got := f.deleting(); len(got) != 0 {
			t.Errorf("deleting %v before the cluster answered", got)
		}
		if c := f.cluster(); c.Spec.Paused == nil || !*c.Spec.Paused {
			t.Error("the cluster was unpaused before it answered")
		}
	}
	f.reconcile()

	if f.apis.asked != 3 {
		t.Errorf("asked the cluster %d times, want 3", f.apis.asked)
	}
	if st := f.status(); st.Phase != RestoreSucceeded {
		t.Errorf("status %+v", st)
	}
	if got := f.deleting(); !slices.Equal(got, []string{"web-cp-1", "web-cp-2"}) {
		t.Errorf("deleting %v", got)
	}
}

// A cluster whose etcd does not answer is restored all the same, its status saying that etcd as it
// was could not be snapshotted first, and why.
func TestEtcdRestorerRestoresWhatCannotBeSnapshottedFirst(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	f.etcd.err = errors.New("etcdserver: no leader")
	f.reconcile()
	st := f.status()
	if st.Phase != RestoreSucceeded || st.Before != "" || !strings.Contains(st.NoBefore, "no leader") {
		t.Errorf("status %+v", st)
	}
	if e := f.event(); !strings.Contains(e, "No snapshot of etcd as it was could be taken first: reaching etcd: etcdserver: no leader.") {
		t.Errorf("the restore's event %q does not say why etcd as it was is in no snapshot", e)
	}
	stored, err := ListEtcdSnapshots(context.Background(), f.store, snapshotFolder)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].Name != restoreSnapshot {
		t.Errorf("the target holds %+v", stored)
	}
}

// A restore that fails before etcd was restored starts every control plane again as it was and
// replaces no machine.
func TestEtcdRestorerUndoesWhatFailedBeforeRestoring(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failing string
		vmid          int64
		marker        bool
		want          []string
		replaced      bool
	}{
		{"stopping", stepStop, 102, false, []string{"101 stop", "102 stop", "101 start as it was", "102 start as it was", "103 start as it was"}, false},
		{"restoring", stepRestore, 101, false, []string{"101 restore", "101 restored?", "101 start as it was", "102 start as it was", "103 start as it was"}, false},
		{"restoring after the swap", stepRestore, 101, true, []string{"101 restore", "101 restored?", "101 start"}, true},
		{"fetching", stepFetch, 101, false, []string{"101 fetch", "101 clean"}, false},
		{"starting", stepStart, 101, false, []string{"101 restore", "101 start", "101 start"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFixture(t, nil)
			f.guests.fail = func(vmid int64, step string) error {
				if step == stepRestored && !tc.marker {
					return errors.New("exit status 1")
				}
				if step == tc.failing && vmid == tc.vmid {
					return errors.New("exit status 1")
				}
				return nil
			}
			f.reconcile()
			runs := slices.DeleteFunc(f.guests.runs(), func(r string) bool { return strings.HasSuffix(r, stepPing) })
			if !hasTail(runs, tc.want) {
				t.Errorf("ran %v, want it to end %v", runs, tc.want)
			}
			st := f.status()
			if st.Phase != RestoreFailed || !strings.Contains(st.Message, "exit status 1") {
				t.Errorf("status %+v", st)
			}
			if got := f.deleting(); (len(got) == 2) != tc.replaced {
				t.Errorf("deleting %v", got)
			}
			// The status names as replaced only machines that were.
			if (len(st.Replaced) == 2) != tc.replaced {
				t.Errorf("replaced %v", st.Replaced)
			}
			say := "etcd was not changed, every control plane runs as before"
			if tc.replaced {
				say = "etcd was restored, the cluster runs again"
			}
			if tc.failing == stepStart {
				// Recovery's own start failed too, so nothing is said to have been finished.
				say = ""
			}
			if (say != "" && !strings.Contains(st.Message, say)) || (say == "" && strings.Contains(st.Message, "etcd was ")) {
				t.Errorf("message %q does not say %q", st.Message, say)
			}
			if left := f.transcoded(); len(left) != 0 {
				t.Errorf("left %v in the target", left)
			}
		})
	}
}

func hasTail(got, want []string) bool {
	return len(got) >= len(want) && slices.Equal(got[len(got)-len(want):], want)
}

// A controller that stopped during a restore finishes what was restored when it starts again.
func TestEtcdRestorerFinishesARestoreInterrupted(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, func(c *clusterv1.Cluster) {
		c.Spec.Paused = new(true)
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreStatusAnnotation, fmt.Sprintf(
			`{"snapshot":%q,"requestedAt":%q,"phase":"Starting","machine":"web-cp-0","replaced":["web-cp-1","web-cp-2"],"started":%q,"paused":true}`,
			restoreSnapshot, restoreAsked.Format(time.RFC3339), restoreAsked.Format(time.RFC3339)))
	})
	f.reconcile()
	if got := f.guests.runs(); !slices.Equal(got, []string{"101 start"}) {
		t.Errorf("ran %v", got)
	}
	st := f.status()
	if st.Phase != RestoreFailed || !strings.Contains(st.Message, "restarted") || !strings.Contains(st.Message, "etcd was restored, the cluster runs again") {
		t.Errorf("status %+v", st)
	}
	if got := f.deleting(); !slices.Equal(got, []string{"web-cp-1", "web-cp-2"}) {
		t.Errorf("deleting %v", got)
	}
}

// A reconcile queued while a restore ran can start before the cache has the restore's end: the
// restore is not taken for one the controller was stopped in, nothing runs again, and how it ended
// stays.
func TestEtcdRestorerReadsPastTheCache(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	var during *clusterv1.Cluster
	f.guests.seen = func(_ int64, step, _ string) {
		if step == stepFetch {
			during = f.cluster()
		}
	}
	f.guests.fail = func(_ int64, step string) error {
		if step == stepFetch {
			return errors.New("curl: (60) SSL certificate problem")
		}
		return nil
	}
	f.reconcile()
	ended, ran := f.status(), len(f.guests.runs())

	kube, ok := f.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fixture's client does not watch")
	}
	served := false
	f.r.Client = interceptor.NewClient(kube, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if cached, isCluster := obj.(*clusterv1.Cluster); isCluster && !served {
				served = true
				during.DeepCopyInto(cached)
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	f.reconcile()
	if got := f.guests.runs(); len(got) != ran {
		t.Errorf("ran %v after the restore ended", got[ran:])
	}
	if st := f.status(); st.Phase != RestoreFailed || st.Message != ended.Message {
		t.Errorf("the restore that ended %q now says %q", ended.Message, st.Message)
	}
}

// newK3sRecovery is a k3s cluster whose roll has stalled, asked to recover keeping web-cp-0.
func newK3sRecovery(t *testing.T, status string) *restoreFixture {
	t.Helper()
	return newRestoreFixture(t, func(c *clusterv1.Cluster) {
		c.Spec.Topology.ClassRef.Name = ClassPrefix + string(templates.K3s)
		meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{Type: RollStalledCondition, Status: metav1.ConditionTrue, Reason: "SuccessorNotReady"})
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreAnnotation,
			fmt.Sprintf(`{"machine":"web-cp-0","by":"root@pam","at":%q}`, restoreAsked.Format(time.RFC3339)))
		if status != "" {
			metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreStatusAnnotation, status)
		}
	})
}

// hooksAtDelete records each Machine's pre-terminate hook as it is deleted, and fails every patch
// of a Machine with refuse.
func hooksAtDelete(t *testing.T, f *restoreFixture, refuse error) map[string]string {
	t.Helper()
	kube, ok := f.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fixture's client does not watch")
	}
	hooks := map[string]string{}
	f.r.Client = interceptor.NewClient(kube, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, machine := obj.(*clusterv1.Machine); machine && refuse != nil {
				return refuse
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			m := &clusterv1.Machine{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), m); err != nil {
				return err
			}
			hooks[m.Name] = m.Annotations[clusterv1.PreTerminateDeleteHookAnnotationPrefix]
			return c.Delete(ctx, obj, opts...)
		},
	})
	return hooks
}

// A k3s recovery whose API answers deletes the other machines with the hook that removes their
// etcd members, also when the controller restarted while replacing them.
func TestEtcdRestorerHooksK3sMembersItRemoves(t *testing.T) {
	t.Parallel()
	asked := restoreAsked.Format(time.RFC3339)
	for name, status := range map[string]string{
		"asked": "",
		"restarted while replacing": fmt.Sprintf(
			`{"reset":true,"answered":true,"requestedAt":%q,"phase":"Replacing","machine":"web-cp-0","replaced":["web-cp-1","web-cp-2"],"started":%q}`,
			asked, asked),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newK3sRecovery(t, status)
			hooks := hooksAtDelete(t, f, nil)
			f.reconcile()
			if want := map[string]string{"web-cp-1": "k3s", "web-cp-2": "k3s"}; !maps.Equal(hooks, want) {
				t.Errorf("hooks at deletion %v, want %v", hooks, want)
			}
			if st := f.status(); st.Phase != RestoreSucceeded || !strings.Contains(st.Message, "nothing was reset") {
				t.Errorf("status %+v", st)
			}
		})
	}
}

func TestEtcdRestorerKeepsAK3sMachineItCannotHook(t *testing.T) {
	t.Parallel()
	f := newK3sRecovery(t, "")
	hooks := hooksAtDelete(t, f, errors.New("admission refused"))
	f.reconcile()
	if len(hooks) != 0 {
		t.Errorf("deleted %v", hooks)
	}
	if st := f.status(); st.Phase != RestoreFailed || !strings.Contains(st.Message, "admission refused") {
		t.Errorf("status %+v", st)
	}
}

func TestEtcdRestorerSetsNoHookAfterAK3sReset(t *testing.T) {
	t.Parallel()
	f := newK3sRecovery(t, "")
	f.apis.down = 1
	hooks := hooksAtDelete(t, f, nil)
	f.reconcile()
	if want := map[string]string{"web-cp-1": "", "web-cp-2": ""}; !maps.Equal(hooks, want) {
		t.Errorf("hooks at deletion %v, want %v", hooks, want)
	}
	if st := f.status(); st.Phase != RestoreSucceeded || st.Answered {
		t.Errorf("status %+v", st)
	}
}

// A restore whose pause of the cluster fails changes nothing, and its status names no machine as
// replaced.
func TestEtcdRestorerThatCannotPauseReplacesNothing(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	kube, ok := f.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fixture's client does not watch")
	}
	failed := false
	f.r.Client = interceptor.NewClient(kube, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if data, err := patch.Data(obj); err == nil && !failed && strings.Contains(string(data), `"paused":true`) {
				failed = true
				return errors.New("the API server timed out")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	f.reconcile()
	st := f.status()
	if !failed || st.Phase != RestoreFailed || len(st.Replaced) != 0 {
		t.Errorf("pause failed %v, status %+v", failed, st)
	}
	if runs := f.guests.runs(); slices.ContainsFunc(runs, func(r string) bool { return !strings.HasSuffix(r, stepPing) }) {
		t.Errorf("ran %v", runs)
	}
}

// A pause or an unpause that the API server answers with a webhook's timeout is made again, so the
// restore succeeds and the cluster is not left paused.
func TestEtcdRestorerPatchesAgainPastASlowWebhook(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	kube, ok := f.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fixture's client does not watch")
	}
	slow := apierrors.NewInternalError(errors.New(`failed calling webhook "clusters.kubehenge.dev": context deadline exceeded`))
	var mu sync.Mutex
	failed := map[string]bool{}
	f.r.Client = interceptor.NewClient(kube, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			data, err := patch.Data(obj)
			for _, part := range []string{`"paused":true`, `"paused":null`} {
				mu.Lock()
				first := err == nil && strings.Contains(string(data), part) && !failed[part]
				failed[part] = failed[part] || first
				mu.Unlock()
				if first {
					return slow
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	f.reconcile()
	if st := f.status(); st.Phase != RestoreSucceeded || len(failed) != 2 {
		t.Errorf("failed %v, status %+v", failed, st)
	}
}

// A restore that succeeds after one left etcd on the first node alone takes that condition away.
func TestEtcdRestorerClearsEtcdOnOneNode(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, func(c *clusterv1.Cluster) {
		meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{Type: EtcdAloneCondition, Status: metav1.ConditionTrue, Reason: EtcdAloneReason, Message: "etcd runs on web-cp-0 alone"})
	})
	f.reconcile()
	if st := f.status(); st.Phase != RestoreSucceeded {
		t.Fatalf("status %+v", st)
	}
	if c := meta.FindStatusCondition(f.cluster().Status.Conditions, EtcdAloneCondition); c != nil {
		t.Errorf("the condition stayed: %+v", c)
	}
}

// staleClusters has f's restorer read every Cluster as it was before the restore, as a cache that
// lags behind the restorer's own writes does.
func staleClusters(t *testing.T, f *restoreFixture, patch func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error) {
	t.Helper()
	kube, ok := f.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fixture's client does not watch")
	}
	stale := f.cluster()
	f.r.Client = interceptor.NewClient(kube, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if cached, isCluster := obj.(*clusterv1.Cluster); isCluster {
				stale.DeepCopyInto(cached)
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Patch: patch,
	})
}

// A cache behind the restorer's own writes, and Cluster API writing the cluster as it is
// unpaused, leave the restore as it ended: succeeded, with the request taken away.
func TestEtcdRestorerRecordsPastAStaleCache(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	staleClusters(t, f, func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if err := c.Patch(ctx, obj, patch, opts...); err != nil {
			return err
		}
		now := &clusterv1.Cluster{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), now); err != nil {
			return err
		}
		metav1.SetMetaDataLabel(&now.ObjectMeta, "cluster.x-k8s.io/touched", strconv.Itoa(len(f.guests.runs())))
		return c.Update(ctx, now)
	})
	f.reconcile()
	if st := f.status(); st.Phase != RestoreSucceeded {
		t.Errorf("status %+v", st)
	}
}

// A final record the API server refuses is made again by the next reconcile, as the restore ended.
// The restore is not taken for one the controller was stopped in, and nothing runs again.
func TestEtcdRestorerRecordsAgainWhatItCouldNotRecord(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	refused := false
	staleClusters(t, f, func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
		if patch.Type() == types.JSONPatchType && !refused {
			refused = true
			return apierrors.NewServiceUnavailable("etcd leader changed")
		}
		return c.Patch(ctx, obj, patch, opts...)
	})
	if _, err := f.r.Reconcile(context.Background(), ctrl.Request{Namespace: "team-a", Name: "web"}); err == nil || !refused {
		t.Fatalf("the refused record went unnoticed: %v", err)
	}
	ran := len(f.guests.runs())
	f.reconcile()
	if got := f.guests.runs(); len(got) != ran {
		t.Errorf("ran %v after the restore ended", got[ran:])
	}
	if st := f.status(); st.Phase != RestoreSucceeded {
		t.Errorf("status %+v", st)
	}
}

// A request that takes the place of the one restored stays, and the status records how the one
// restored ended.
func TestEtcdRestorerLeavesTheNextRequest(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	next := fmt.Sprintf(`{"snapshot":%q,"target":"store","by":"root@pam","at":%q}`, restoreSnapshot, restoreAsked.Add(time.Hour).Format(time.RFC3339))
	f.guests.seen = func(_ int64, step, _ string) {
		if step != stepFetch {
			return
		}
		c := f.cluster()
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreAnnotation, next)
		if err := f.kube.Update(context.Background(), c); err != nil {
			t.Error(err)
		}
	}
	f.reconcile()
	c := f.cluster()
	if c.Annotations[EtcdRestoreAnnotation] != next {
		t.Errorf("the next request is %q", c.Annotations[EtcdRestoreAnnotation])
	}
	if st, ok := EtcdRestoreStatusOf(c); !ok || st.Phase != RestoreSucceeded || !st.RequestedAt.Equal(restoreAsked) {
		t.Errorf("status %+v", st)
	}
}

func TestEtcdRestorerRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		change     func(*restoreFixture)
	}{
		{"without the guest agent", "automatic restore is off", func(f *restoreFixture) { f.r.Guests = nil }},
		{"another minor", "Kubernetes v1.36", func(f *restoreFixture) {
			keys, err := clusterKeys(context.Background(), f.kube, f.cluster(), false)
			if err != nil {
				f.t.Fatal(err)
			}
			f.putSnapshot(restoreSnapshot, string(keys.Data[BackupKeysKeyEtcd]), "v1.36.4+rke2r1")
		}},
		{"a snapshot that is gone", "no such object", func(f *restoreFixture) {
			_ = f.store.Remove(context.Background(), snapshotFolder+"/"+restoreSnapshot)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFixture(t, nil)
			tc.change(f)
			f.reconcile()
			if runs := slices.DeleteFunc(f.guests.runs(), func(r string) bool { return strings.HasSuffix(r, stepPing) }); len(runs) != 0 {
				t.Errorf("ran %v", runs)
			}
			if st := f.status(); st.Phase != RestoreFailed || !strings.Contains(st.Message, tc.want) {
				t.Errorf("status %+v, want a message naming %q", st, tc.want)
			}
			if got := f.deleting(); len(got) != 0 {
				t.Errorf("deleting %v", got)
			}
		})
	}
}

// A control-plane VM that no longer exists holds no etcd either: the restore goes on with the
// members that remain and says which were missing.
func TestEtcdRestorerGoesOnWithoutVMsThatNoLongerExist(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		destroyed []int64
		missing   []string
	}{
		"one of three": {[]int64{103}, []string{"web-cp-2"}},
		"two of three": {[]int64{102, 103}, []string{"web-cp-1", "web-cp-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFixture(t, nil)
			f.guests.destroyed = map[int64]bool{}
			for _, vmid := range tc.destroyed {
				f.guests.destroyed[vmid] = true
			}
			f.reconcile()
			for _, r := range f.guests.runs() {
				if vmid, _, _ := strings.Cut(r, " "); f.guests.destroyed[mustVMID(t, vmid)] {
					t.Errorf("ran %s on a VM that no longer exists", r)
				}
			}
			st := f.status()
			if st.Phase != RestoreSucceeded || st.Machine != "web-cp-0" {
				t.Fatalf("status %+v", st)
			}
			slices.Sort(st.Missing)
			if !slices.Equal(st.Missing, tc.missing) {
				t.Errorf("missing %v, want %v", st.Missing, tc.missing)
			}
			for _, m := range tc.missing {
				if !slices.Contains(st.Replaced, m) || !strings.Contains(st.Message, m) {
					t.Errorf("%s is not replaced, or the message does not name it: %+v", m, st)
				}
			}
		})
	}
}

func TestEtcdRestorerSaysWhenNoControlPlaneVMExists(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	f.guests.destroyed = map[int64]bool{101: true, 102: true, 103: true}
	f.reconcile()
	st := f.status()
	if st.Phase != RestoreFailed || !strings.Contains(st.Message, "no control-plane VM of the cluster exists") || strings.Contains(st.Message, "VM 101") {
		t.Errorf("status %+v", st)
	}
	if got := f.deleting(); len(got) != 0 {
		t.Errorf("deleting %v", got)
	}
}

// A control-plane VM that runs but whose guest agent does not answer is replaced with the others.
func TestEtcdRestorerReplacesAVMWhoseAgentDoesNotAnswer(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	f.guests.fail = func(vmid int64, step string) error {
		if vmid == 103 && step == stepPing {
			return errors.New("QEMU guest agent is not running")
		}
		return nil
	}
	f.reconcile()
	if st := f.status(); st.Phase != RestoreSucceeded || !slices.Equal(st.Replaced, []string{"web-cp-2", "web-cp-1"}) {
		t.Errorf("status %+v", st)
	}
	if got := f.deleting(); !slices.Contains(got, "web-cp-2") {
		t.Errorf("deleting %v", got)
	}
}

func mustVMID(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A control-plane VM that is off runs no etcd to stop: it is replaced with the others.
func TestEtcdRestorerReplacesAVMThatIsOff(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	f.guests.off[103] = true
	f.reconcile()
	for _, r := range f.guests.runs() {
		if strings.HasPrefix(r, "103 ") {
			t.Errorf("ran %s on a VM that is off", r)
		}
	}
	if st := f.status(); st.Phase != RestoreSucceeded || !slices.Equal(st.Replaced, []string{"web-cp-2", "web-cp-1"}) {
		t.Errorf("status %+v", st)
	}
}

func TestPlanEtcdRestore(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	snapshot := &EtcdSnapshot{Name: restoreSnapshot, KubernetesVersion: "v1.37.1+rke2r1", Distribution: "rke2", SHA256: strings.Repeat("a", 64)}
	plan, err := PlanEtcdRestore(context.Background(), f.kube, f.cluster(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Steps) != 9 || !slices.Equal(plan.Replaced, []string{"web-cp-1", "web-cp-2"}) {
		t.Fatalf("plan %+v", plan)
	}
	for i, want := range []string{
		`"paused":true`, "systemctl stop rke2-server", strings.Repeat("a", 64) + "  snapshot.db",
		// RKE2's restore keeps the snapshot's revision and checks the checksum a snapshot ends with.
		"etcdutl snapshot restore snapshot.db --data-dir restored --bump-revision 1000000000 --mark-compacted && " +
			"openssl dgst -sha256 -binary restored/member/snap/db | cat restored/member/snap/db - > snapshot.db",
		"install -D -m 600 snapshot.db " + RestoreSnapshotPath,
		"--cluster-reset-restore-path", "systemctl start", "delete machine --wait=false web-cp-1 web-cp-2", `"paused":false`,
	} {
		if !strings.Contains(plan.Steps[i].Command, want) {
			t.Errorf("step %d %q has no %q:\n%s", i, plan.Steps[i].Title, want, plan.Steps[i].Command)
		}
	}
	if plan.Steps[1].Where != "web-cp-0, web-cp-1, web-cp-2" || plan.Steps[4].Where != "web-cp-0" || plan.Steps[5].Where != "web-cp-0" {
		t.Errorf("stopped on %q, copied to %q, restored on %q", plan.Steps[1].Where, plan.Steps[4].Where, plan.Steps[5].Where)
	}
	kubeadm := f.cluster()
	kubeadm.Spec.Topology.ClassRef.Name = ClassPrefix + string(templates.Kubeadm)
	kubeadmSnapshot := *snapshot
	kubeadmSnapshot.Distribution = string(templates.Kubeadm)
	plan, err = PlanEtcdRestore(context.Background(), f.kube, kubeadm, &kubeadmSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	// kubeadm's restore moves the revision on itself, from the snapshot copied as it is.
	if len(plan.Steps) != 7 || !strings.Contains(plan.Steps[2].Command, strings.Repeat("a", 64)+"  "+RestoreSnapshotPath) ||
		!strings.Contains(plan.Steps[3].Command, "--bump-revision 1000000000 --mark-compacted") {
		t.Errorf("kubeadm's plan %+v", plan)
	}
	other := *snapshot
	other.KubernetesVersion = "v1.36.4+rke2r1"
	if _, err := PlanEtcdRestore(context.Background(), f.kube, f.cluster(), &other); err == nil {
		t.Error("planned a restore across a Kubernetes minor")
	}
	forged := *snapshot
	forged.SHA256 = strings.Repeat("a", 60) + "' x; touch /pwned; echo '"
	if plan, err := PlanEtcdRestore(context.Background(), f.kube, f.cluster(), &forged); err == nil {
		t.Errorf("planned a restore whose checksum is a command: %+v", plan)
	}
}

func TestRestorable(t *testing.T) {
	t.Parallel()
	c := etcdCluster(`{}`)
	sum := strings.Repeat("0123456789abcdef", 4)
	for _, tc := range []struct {
		s  EtcdSnapshot
		ok bool
	}{
		{EtcdSnapshot{Name: "s", Distribution: "rke2", KubernetesVersion: "v1.37.4+rke2r2", SHA256: sum}, true},
		{EtcdSnapshot{Name: "s", SHA256: sum}, true},
		{EtcdSnapshot{Name: "s", Distribution: "k3s", KubernetesVersion: "v1.37.1+k3s1", SHA256: sum}, false},
		{EtcdSnapshot{Name: "s", Distribution: "rke2", KubernetesVersion: "v1.38.0+rke2r1", SHA256: sum}, false},
		// The checksum goes into a command run as root.
		{EtcdSnapshot{Name: "s"}, false},
		{EtcdSnapshot{Name: "s", SHA256: strings.ToUpper(sum)}, false},
		{EtcdSnapshot{Name: "s", SHA256: sum[1:]}, false},
		{EtcdSnapshot{Name: "s", SHA256: sum + "0"}, false},
		{EtcdSnapshot{Name: "s", SHA256: sum[:60] + "';id'"}, false},
		{EtcdSnapshot{Name: "s", SHA256: sum[:63] + "\n"}, false},
	} {
		if err := Restorable(c, &tc.s); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc.s, err)
		}
	}
}

// The scripts that change etcd's data and those that start it take one lock before anything else, so
// that a start cannot run under a restore script a cut-off call left running.
func TestRestoreScriptsShareALock(t *testing.T) {
	t.Parallel()
	for _, d := range []templates.Distribution{templates.Kubeadm, templates.RKE2, templates.K3s} {
		s, err := restoreScriptsFor(d)
		if err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"restore": s.Restore, "reset": s.Reset, "start without waiting": s.StartNoWait, "restored": s.Restored} {
			_, after, found := strings.Cut(body, "wait_for() {")
			lock := strings.Index(after, "flock -w")
			if !found || lock < 0 || !strings.Contains(after[:lock], restoreLockFile) {
				t.Errorf("%s %s takes no lock", d, name)
				continue
			}
			for _, first := range []string{"etcdutl", "server --cluster-reset", "systemctl start", "mv ", "test -e"} {
				if i := strings.Index(after, first); i >= 0 && i < lock {
					t.Errorf("%s %s runs %q before it takes the lock", d, name, first)
				}
			}
		}
		for _, body := range []string{s.Restore, s.Reset} {
			if strings.Contains(body, "snapshot restore") || strings.Contains(body, "--cluster-reset") {
				if !strings.Contains(body, "9>&-") {
					t.Errorf("%s keeps the lock open in the process that restores", d)
				}
			}
		}
	}
}

// Every distribution's scripts are bash that parses, keep their input to themselves, and do what
// their distribution restores with. Talos has none.
// The hold disables the unit of RKE2 and k3s, so every start enables it again.
func TestRestoreStartsEnableWhatTheHoldDisabled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		d    templates.Distribution
		unit string
	}{{templates.RKE2, "rke2-server"}, {templates.K3s, "k3s"}} {
		d, unit := tc.d, tc.unit
		s, err := restoreScriptsFor(d)
		if err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"start": s.Start, "start without waiting": s.StartNoWait} {
			if !strings.Contains(body, "systemctl enable "+unit) {
				t.Errorf("%s %s does not enable %s again", d, name, unit)
			}
		}
	}
}

func TestRestoreScripts(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	// The bash found first on that system may be a launcher for another one rather than a shell.
	check := err == nil && runtime.GOOS != "windows"
	for d, want := range map[templates.Distribution]string{ //nolint:exhaustive // Talos is refused, below
		templates.Kubeadm: "etcdutl snapshot restore",
		templates.RKE2:    "rke2 server --cluster-reset",
		templates.K3s:     "k3s server --cluster-reset",
	} {
		s, err := restoreScriptsFor(d)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.Restore, want) || !strings.Contains(s.Reset, want) {
			t.Errorf("%s restores or resets without %q", d, want)
		}
		// A reset keeps the node's own database rather than reading a snapshot it was handed.
		if strings.Contains(s.Reset, "--cluster-reset-restore-path") || d == templates.Kubeadm && !strings.Contains(s.Reset, `cp "$data/member/snap/db"`) {
			t.Errorf("%s resets from a snapshot:\n%s", d, s.Reset)
		}
		if d == templates.Kubeadm && (!strings.Contains(s.Reset, "--skip-hash-check") || strings.Contains(s.Restore, "skip=(--skip-hash-check)")) {
			t.Error("kubeadm checks the snapshot's hash on a reset, or skips it on a restore")
		}
		// The scripts keep their files to root, while the server they run makes containers, whose mount
		// points a CIS-hardened etcd running as its own user has to pass, as its service does.
		if d != templates.Kubeadm {
			for name, body := range map[string]string{"restore": s.Restore, "reset": s.Reset} {
				if !strings.Contains(body, "umask 077\n") || !strings.Contains(body, "(umask 022 && "+want) {
					t.Errorf("%s's %s does not run the server under the service's umask:\n%s", d, name, body)
				}
			}
		}
		// RKE2's and k3s's restore keeps the snapshot's revision, so the controller moves it on.
		if s.Bumps != (d == templates.Kubeadm) {
			t.Errorf("%s says its restore moves the revision on: %v", d, s.Bumps)
		}
		if d == templates.Kubeadm {
			// A client's cache from before the restore holds revisions the restored etcd reuses.
			for _, flag := range []string{"--bump-revision 1000000000", "--mark-compacted"} {
				if !strings.Contains(s.Restore, flag) {
					t.Errorf("kubeadm restores without %s", flag)
				}
			}
			loop := "for m in etcd kube-apiserver kube-controller-manager kube-scheduler; do"
			if !strings.Contains(s.Stop, loop) || !strings.Contains(s.Start, loop) || !strings.Contains(s.StartNoWait, loop) {
				t.Error("kubeadm does not stop and start its whole control plane around the restore")
			}
		}
		for name, body := range map[string]string{
			"stop": s.Stop, "restore": s.Restore, "reset": s.Reset, "start": s.Start, "start without waiting": s.StartNoWait,
			"restored": s.Restored, "clean": s.Clean,
			"fetch":                        fetchScriptFor("https://s3.example.org/x?a=1&b='2'", "pass'word", "abc", "-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n"),
			"fetch without CA":             fetchScriptFor("https://s3.example.org/x", "password", "abc", ""),
			"fetch through the API server": receivedScriptFor(RestoreWorkDir+"/received-ab.enc", "pass'word", "abc"),
		} {
			if !strings.HasSuffix(body, "} </dev/null\n") {
				t.Errorf("%s %s reads its standard input", d, name)
			}
			if check {
				cmd := exec.CommandContext(t.Context(), bash, "-n") //nolint:gosec // the bash found on the path, only parsing
				cmd.Stdin = strings.NewReader(body)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("%s %s does not parse: %v\n%s", d, name, err, out)
				}
			}
		}
	}
	if _, err := restoreScriptsFor(templates.Talos); err == nil {
		t.Error("offered a restore for Talos")
	}
	if got := script("echo\n", "password", "it's"); !strings.HasPrefix(got, `password='it'\''s'`+"\n") {
		t.Errorf("quoted %q", got)
	}
}

// opensslOpen decrypts what opensslSeal encrypted, as "openssl enc -d" does.
func opensslOpen(data []byte, password string) ([]byte, error) {
	header := len(opensslMagic) + opensslSaltSize
	if len(data) < header || string(data[:len(opensslMagic)]) != opensslMagic {
		return nil, errors.New("no openssl header")
	}
	stream, err := opensslStream(password, data[len(opensslMagic):header])
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(data)-header)
	stream.XORKeyStream(out, data[header:])
	return out, nil
}

// The node decrypts the transcoded snapshot with openssl, which has to read what opensslSeal
// wrote.
func TestOpensslSealIsWhatOpensslDecrypts(t *testing.T) {
	t.Parallel()
	plain := etcdData(100 << 10)
	password, err := newRestorePassword()
	if err != nil {
		t.Fatal(err)
	}
	r, err := opensslSeal(bytes.NewReader(plain), password)
	if err != nil {
		t.Fatal(err)
	}
	sealedData, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := opensslOpen(sealedData, password)
	if err != nil || !bytes.Equal(opened, plain) {
		t.Fatalf("does not decrypt: %v", err)
	}
	openssl, err := exec.LookPath("openssl")
	if err != nil {
		t.Log("no openssl here; the Go decryption above stands in for it")
		return
	}
	in := t.TempDir() + "/snapshot.enc"
	if err = os.WriteFile(in, sealedData, 0o600); err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // the openssl found on the path, on the test's own file
	cmd := exec.CommandContext(t.Context(), openssl, "enc", "-d", "-aes-256-ctr", "-pbkdf2", "-iter", strconv.Itoa(opensslIterations), "-md", "sha256",
		"-pass", "env:KUBEHENGE_PASSWORD", "-in", in)
	cmd.Env = append(os.Environ(), "KUBEHENGE_PASSWORD="+password)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	got, err := cmd.Output()
	if err != nil || !bytes.Equal(got, plain) {
		t.Errorf("openssl decrypted %d of %d bytes: %v %s", len(got), len(plain), err, stderr.String())
	}
}
