package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// etcdBounds are the buckets etcd's histogram of write-ahead log syncs has: 1 ms, doubling.
var etcdBounds = []string{"0.001", "0.002", "0.004", "0.008", "0.016", "0.032", "0.064", "0.128", "+Inf"}

// fsyncMetrics is an etcd member's /metrics with these counts in the buckets (not cumulative), and
// other metrics around them.
func fsyncMetrics(counts ...uint64) string {
	var b strings.Builder
	b.WriteString("# HELP etcd_disk_wal_fsync_duration_seconds The latency distributions of fsync called by WAL.\n")
	b.WriteString("# TYPE etcd_disk_wal_fsync_duration_seconds histogram\n")
	b.WriteString("etcd_disk_backend_commit_duration_seconds_bucket{le=\"0.001\"} 7\n")
	var total uint64
	for i, bound := range etcdBounds {
		if i < len(counts) {
			total += counts[i]
		}
		fmt.Fprintf(&b, "etcd_disk_wal_fsync_duration_seconds_bucket{le=%q} %d\n", bound, total)
	}
	fmt.Fprintf(&b, "etcd_disk_wal_fsync_duration_seconds_sum 1.5\netcd_disk_wal_fsync_duration_seconds_count %d\n", total)
	return b.String()
}

func TestFsyncQuantile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		counts []uint64
		low    time.Duration
		high   time.Duration
		syncs  uint64
	}{
		{"a fast disk", []uint64{0, 900, 90, 10}, time.Millisecond, 8 * time.Millisecond, 1000},
		{"just under the limit", []uint64{0, 0, 0, 0, 990, 10}, 16 * time.Millisecond, 25 * time.Millisecond, 1000},
		{"just over the limit", []uint64{0, 0, 0, 0, 900, 100}, 25*time.Millisecond + 1, 32 * time.Millisecond, 1000},
		{"a slow disk", []uint64{0, 0, 0, 0, 0, 400, 500, 100}, 32 * time.Millisecond, 128 * time.Millisecond, 1000},
		{"past the last bound", []uint64{0, 0, 0, 0, 0, 0, 0, 0, 1000}, 128 * time.Millisecond, 128 * time.Millisecond, 1000},
		{"no syncs yet", nil, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			buckets, err := fsyncBuckets(strings.NewReader(fsyncMetrics(tc.counts...)))
			p99, syncs := quantileOf(buckets)
			if err != nil || syncs != tc.syncs || p99 < tc.low || p99 > tc.high {
				t.Errorf("p99 %s over %d syncs, %v; want %s to %s over %d", p99, syncs, err, tc.low, tc.high, tc.syncs)
			}
		})
	}
	for name, text := range map[string]string{
		"no histogram":   "etcd_server_has_leader 1\n",
		"a broken line":  `etcd_disk_wal_fsync_duration_seconds_bucket{le="0.001"}` + "\n",
		"a bad number":   `etcd_disk_wal_fsync_duration_seconds_bucket{le="0.001"} many` + "\n",
		"no le label":    `etcd_disk_wal_fsync_duration_seconds_bucket{foo="x"} 3` + "\n",
		"a bad le label": `etcd_disk_wal_fsync_duration_seconds_bucket{le="soon"} 3` + "\n",
	} {
		if _, err := fsyncBuckets(strings.NewReader(text)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestEtcdLatencyConditionThreshold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		members []MemberFsync
		slow    bool
	}{
		{"under the limit", []MemberFsync{{Member: "etcd-a", P99: 24 * time.Millisecond, Syncs: 5000}}, false},
		{"exactly at the limit", []MemberFsync{{Member: "etcd-a", P99: EtcdFsyncLimit, Syncs: 5000}}, false},
		{"over the limit", []MemberFsync{{Member: "etcd-a", P99: 26 * time.Millisecond, Syncs: 5000}}, true},
		{"one member of three", []MemberFsync{{Member: "etcd-a", P99: 3 * time.Millisecond, Syncs: 5000}, {Member: "etcd-b", P99: 90 * time.Millisecond, Syncs: 5000}, {Member: "etcd-c", Syncs: 5000}}, true},
		{"too few syncs to tell", []MemberFsync{{Member: "etcd-a", P99: 400 * time.Millisecond, Syncs: 12}}, false},
	} {
		cond := EtcdLatencyConditionOf(tc.members)
		if (cond != nil) != tc.slow {
			t.Errorf("%s: condition %+v", tc.name, cond)
		}
	}
	three := []MemberFsync{{Member: "etcd-a", P99: 41 * time.Millisecond, Syncs: 5000}, {Member: "etcd-b", P99: 41 * time.Millisecond, Syncs: 5000}, {Member: "etcd-c", P99: 41 * time.Millisecond, Syncs: 5000}}
	if got := EtcdLatencyConditionOf(three).Message; !strings.Contains(got, ": 41 ms on 3 of 3 nodes.") {
		t.Errorf("all slow: %q", got)
	}
	three[0].P99, three[2].P99 = time.Millisecond, 90*time.Millisecond
	if got := EtcdLatencyConditionOf(three).Message; !strings.Contains(got, ": up to 90 ms on 2 of 3 nodes (etcd-b, etcd-c).") {
		t.Errorf("two slow: %q", got)
	}
	cond := EtcdLatencyConditionOf([]MemberFsync{{Member: "etcd-b", P99: 90 * time.Millisecond, Syncs: 5000}})
	if cond == nil || !strings.Contains(cond.Message, "90 ms on the only node") || !strings.Contains(cond.Message, "Ceph and NFS") {
		t.Fatalf("message %+v", cond)
	}
	if summary := EtcdLatencySummary(cond.Message); strings.Contains(summary, "Ceph") || !strings.Contains(summary, "90 ms on the only node.") || !strings.Contains(summary, "local SSD or NVMe") {
		t.Errorf("summary %q", summary)
	}
}

type fakeEtcdMetrics struct {
	members []MemberFsync
	err     error
	asked   int
}

func (f *fakeEtcdMetrics) WALFsync(context.Context, *clusterv1.Cluster) ([]MemberFsync, error) {
	f.asked++
	return f.members, f.err
}

func TestEtcdLatencyWatch(t *testing.T) {
	t.Parallel()
	c := etcdCluster(`{}`)
	c.Status.Conditions = []metav1.Condition{{
		Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue, Reason: "Initialised", LastTransitionTime: metav1.Now(),
	}}
	f := newEtcdFixture(t, c)
	etcd := &fakeEtcdMetrics{members: []MemberFsync{{Member: "etcd-a", P99: 60 * time.Millisecond, Syncs: 9000}}}
	recorder := events.NewFakeRecorder(10)
	w := &EtcdLatencyWatch{Client: f.kube, Reader: f.kube, ClassNamespace: "kubehenge-system", Etcd: etcd, Events: recorder}
	look := func() *metav1.Condition {
		t.Helper()
		if err := w.watch(t.Context(), f.cluster()); err != nil {
			t.Fatal(err)
		}
		return meta.FindStatusCondition(f.cluster().Status.Conditions, EtcdLatencyCondition)
	}
	if cond := look(); cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != EtcdLatencySlow {
		t.Fatalf("condition %+v for a slow disk", cond)
	}
	if e := <-recorder.Events; !strings.Contains(e, "Warning "+EtcdLatencyCondition) {
		t.Errorf("event %q", e)
	}
	// A look that fails leaves what is said.
	etcd.members, etcd.err = nil, errors.New("no etcd member of the cluster is running and ready")
	if err := w.watch(t.Context(), f.cluster()); err == nil {
		t.Error("a failed reading was not reported")
	}
	if meta.FindStatusCondition(f.cluster().Status.Conditions, EtcdLatencyCondition) == nil {
		t.Error("a failed reading cleared the condition")
	}
	// Once the disk is fast, it goes.
	etcd.members, etcd.err = []MemberFsync{{Member: "etcd-a", P99: 4 * time.Millisecond, Syncs: 9500}}, nil
	if cond := look(); cond != nil {
		t.Errorf("condition %+v kept for a fast disk", cond)
	}
	if e := <-recorder.Events; !strings.Contains(e, "EtcdDiskFast") {
		t.Errorf("event %q", e)
	}
}

func TestEtcdLatencyWatchReadsOnlyClustersThatAreUp(t *testing.T) {
	t.Parallel()
	ready := metav1.Condition{Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue, Reason: "Initialised", LastTransitionTime: metav1.Now()}
	etcd := &fakeEtcdMetrics{members: []MemberFsync{{Member: "etcd-a", P99: time.Second, Syncs: 9000}}}
	w := func(f *etcdFixture) *EtcdLatencyWatch {
		return &EtcdLatencyWatch{Client: f.kube, Reader: f.kube, ClassNamespace: "kubehenge-system", Etcd: etcd}
	}
	notUp := etcdCluster(`{}`)
	notUp.Status.Conditions = nil
	if err := w(newEtcdFixture(t, notUp)).watch(t.Context(), notUp); err != nil || etcd.asked != 0 {
		t.Errorf("a cluster whose control plane is not up was read (%d reads, %v)", etcd.asked, err)
	}
	talos := talosCluster("web", "v1.14.4")
	talos.Namespace = "team-a"
	talos.Status.Conditions = []metav1.Condition{ready}
	if err := w(newEtcdFixture(t, talos)).watch(t.Context(), talos); err != nil || etcd.asked != 1 {
		t.Errorf("a Talos cluster was not read like the others (%d reads, %v)", etcd.asked, err)
	}
}

func windowBuckets(t *testing.T, counts ...uint64) []fsyncBucket {
	t.Helper()
	buckets, err := fsyncBuckets(strings.NewReader(fsyncMetrics(counts...)))
	if err != nil {
		t.Fatal(err)
	}
	return buckets
}

func TestFsyncWindowJudgesRecentSyncs(t *testing.T) {
	t.Parallel()
	var w fsyncWindows
	const uid = "cluster-1"
	slowStart := windowBuckets(t, 0, 0, 0, 0, 0, 0, 0, 1000)
	if m := w.observe(uid, "etcd-a", slowStart); m.Syncs != 0 || m.P99 != 0 {
		t.Fatalf("first reading judged: %+v", m)
	}
	if EtcdLatencyConditionOf([]MemberFsync{w.observe(uid, "etcd-a", slowStart)}) != nil {
		t.Error("a window of no syncs raised the condition")
	}
	fast := windowBuckets(t, 0, 5000, 0, 0, 0, 0, 0, 1000)
	m := w.observe(uid, "etcd-a", fast)
	if m.Syncs != 5000 || m.P99 > EtcdFsyncLimit || EtcdLatencyConditionOf([]MemberFsync{m}) != nil {
		t.Errorf("fast syncs after a slow start: %+v", m)
	}
	slow := windowBuckets(t, 0, 5000, 0, 0, 0, 0, 0, 1200)
	if m := w.observe(uid, "etcd-a", slow); m.Syncs != 200 || m.P99 <= EtcdFsyncLimit || EtcdLatencyConditionOf([]MemberFsync{m}) == nil {
		t.Errorf("sustained slow syncs: %+v", m)
	}
}

func TestFsyncWindowGrowsUntilEnoughSyncs(t *testing.T) {
	t.Parallel()
	var w fsyncWindows
	w.observe("c", "a", windowBuckets(t, 0, 1000))
	if m := w.observe("c", "a", windowBuckets(t, 0, 1040)); m.Syncs != 40 || m.P99 != 0 {
		t.Errorf("a window under the bound judged: %+v", m)
	}
	if m := w.observe("c", "a", windowBuckets(t, 0, 1090, 0, 0, 0, 0, 0, 0, 10)); m.Syncs != 100 {
		t.Errorf("the window did not keep growing: %+v", m)
	}
}

func TestFsyncWindowSurvivesAMemberRestart(t *testing.T) {
	t.Parallel()
	var w fsyncWindows
	w.observe("c", "a", windowBuckets(t, 0, 9000))
	if m := w.observe("c", "a", windowBuckets(t, 0, 30)); m.Syncs != 0 || m.P99 != 0 {
		t.Errorf("a restart gave %+v", m)
	}
	if m := w.observe("c", "a", windowBuckets(t, 0, 330)); m.Syncs != 300 || m.P99 > EtcdFsyncLimit {
		t.Errorf("after a restart %+v", m)
	}
}

func TestFsyncWindowDropsWhatIsGone(t *testing.T) {
	t.Parallel()
	var w fsyncWindows
	now := time.Now()
	w.observe("old", "a", windowBuckets(t, 1))
	w.retain("old", now, []string{"a"})
	w.observe("c", "a", windowBuckets(t, 1))
	w.observe("c", "b", windowBuckets(t, 1))
	w.retain("c", now.Add(2*etcdBaselineKeep), []string{"a"})
	if len(w.clusters) != 1 || len(w.clusters["c"].members) != 1 {
		t.Errorf("kept %+v", w.clusters)
	}
}

func TestEtcdLatencyWatchKeepsTheConditionForAnUnjudgedMember(t *testing.T) {
	t.Parallel()
	c := etcdCluster(`{}`)
	c.Status.Conditions = []metav1.Condition{{
		Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue, Reason: "Initialised", LastTransitionTime: metav1.Now(),
	}}
	f := newEtcdFixture(t, c)
	etcd := &fakeEtcdMetrics{members: []MemberFsync{{Member: "etcd-a", P99: 60 * time.Millisecond, Syncs: 9000}}}
	w := &EtcdLatencyWatch{Client: f.kube, Reader: f.kube, ClassNamespace: "kubehenge-system", Etcd: etcd}
	look := func() *metav1.Condition {
		t.Helper()
		if err := w.watch(t.Context(), f.cluster()); err != nil {
			t.Fatal(err)
		}
		return meta.FindStatusCondition(f.cluster().Status.Conditions, EtcdLatencyCondition)
	}
	if look() == nil {
		t.Fatal("slow disk not raised")
	}
	etcd.members = []MemberFsync{{Member: "etcd-a"}}
	if look() == nil {
		t.Error("a first reading after a restart cleared the condition")
	}
	etcd.members = []MemberFsync{{Member: "etcd-a", P99: 4 * time.Millisecond, Syncs: 500}}
	if look() != nil {
		t.Error("a fast window did not clear the condition")
	}
	etcd.members = []MemberFsync{{Member: "etcd-a"}}
	if look() != nil {
		t.Error("a first reading raised the condition")
	}
}

func TestEtcdLatencyReadsMembersAtOnce(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var started atomic.Int32
	dial := func(ctx context.Context) (net.Conn, error) {
		started.Add(1)
		for started.Load() < 3 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}
		return nil, errors.New("not answering")
	}
	reads := []memberRead{{"a", dial}, {"b", dial}, {"c", dial}}
	members, err := (&EtcdDialer{}).readMembers(ctx, "cluster-1", reads, nil)
	if len(members) != 0 || err == nil || !strings.Contains(err.Error(), "member c: ") {
		t.Errorf("members %+v, error %v", members, err)
	}
	if started.Load() != 3 {
		t.Errorf("%d members were reached, want all 3", started.Load())
	}
}
