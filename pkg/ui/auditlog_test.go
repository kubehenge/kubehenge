package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func auditLine(id, verb, user, stage, extra string) string {
	return `{"kind":"Event","apiVersion":"audit.k8s.io/v1","level":"Metadata","auditID":"` + id + `","stage":"` + stage +
		`","verb":"` + verb + `","user":{"username":"` + user + `","groups":["system:masters"]},"sourceIPs":["10.0.0.9"],` +
		`"stageTimestamp":"2026-10-13T08:30:00.123456Z"` + extra + `}`
}

func TestTheAuditLogReadsTheChangesPeopleMade(t *testing.T) {
	t.Parallel()
	log := strings.Join([]string{
		`I1013 08:30:00.000000       1 controller.go:615] quota admission added evaluator for: leases`,
		auditLine("a1", "patch", "admin", "ResponseComplete",
			`,"objectRef":{"resource":"clusters","namespace":"clusters","name":"web","apiGroup":"cluster.x-k8s.io"},"responseStatus":{"code":200}`),
		auditLine("a2", "delete", "admin", "ResponseComplete",
			`,"impersonatedUser":{"username":"alice"},"objectRef":{"resource":"secrets","namespace":"clusters","name":"web-kubeconfig"},"responseStatus":{"code":403}`),
		auditLine("a3", "create", "admin", "ResponseStarted", `,"objectRef":{"resource":"pods","namespace":"x","name":"y"}`),
		auditLine("a4", "get", "admin", "ResponseComplete", `,"objectRef":{"resource":"pods","namespace":"x","name":"y"}`),
		auditLine("a5", "create", "bob", "ResponseComplete", `,"objectRef":{"resource":"pods","namespace":"x","name":"y","subresource":"exec"}`),
		auditLine("a6", "update", "system:serviceaccount:capi-system:capi-manager", "ResponseComplete",
			`,"objectRef":{"resource":"clusters","namespace":"clusters","name":"web","apiGroup":"cluster.x-k8s.io"}`),
		auditLine("a11", "update", "system:serviceaccount:kubehenge-system:kubehenge-interface", "ResponseComplete",
			`,"objectRef":{"resource":"clusters","namespace":"clusters","name":"web","apiGroup":"cluster.x-k8s.io"}`),
		auditLine("a12", "update", "system:serviceaccount:kube-system:generic-garbage-collector", "ResponseComplete",
			`,"objectRef":{"resource":"secrets","namespace":"clusters","name":"web"}`),
		auditLine("a13", "patch", "system:serviceaccount:argocd:argocd-application-controller", "ResponseComplete",
			`,"objectRef":{"resource":"clusters","namespace":"clusters","name":"db","apiGroup":"cluster.x-k8s.io"}`),
		auditLine("a14", "patch", "system:serviceaccount:flux-system:kustomize-controller", "ResponseComplete",
			`,"objectRef":{"resource":"clusters","namespace":"clusters","name":"cache","apiGroup":"cluster.x-k8s.io"}`),
		auditLine("a7", "patch", "system:node:mgmt-1", "ResponseComplete", `,"objectRef":{"resource":"nodes","name":"mgmt-1"}`),
		auditLine("a8", "create", "bob", "ResponseComplete",
			`,"objectRef":{"resource":"selfsubjectaccessreviews","apiGroup":"authorization.k8s.io"}`),
		auditLine("a9", "update", "bob", "ResponseComplete",
			`,"objectRef":{"resource":"leases","namespace":"x","name":"y","apiGroup":"coordination.k8s.io"}`),
		auditLine("a10", "create", "bob", "ResponseComplete", `,"objectRef":{"resource":"events","namespace":"x","name":"y"}`),
		`{"not":"an event"}`,
	}, "\n")
	stamped := "2026-10-13T08:30:00.123456789Z " + strings.ReplaceAll(log, "\n", "\n2026-10-13T08:30:00.123456789Z ") + "\n"
	var got []activityEntry
	for line := range strings.Lines(stamped) {
		at, message, ok := stampedLine([]byte(strings.TrimSuffix(line, "\n")))
		if !ok || !at.Equal(time.Date(2026, 10, 13, 8, 30, 0, 123456789, time.UTC)) {
			t.Fatalf("the kubelet's time on %q = %v, %v", line, at, ok)
		}
		if e := auditEntry(message); e != nil {
			got = append(got, *e)
		}
	}
	if len(got) != 5 {
		t.Fatalf("entries = %+v, want the five changes that completed", got)
	}
	cluster, refused, exec, gitops, flux := got[0], got[1], got[2], got[3], got[4]
	if cluster.User != "admin" || cluster.What != "changed clusters web" || cluster.Cluster != "clusters/web" ||
		cluster.Details["address"] != "10.0.0.9" || cluster.Details[auditIDKey] != "a1" || cluster.Details[auditVia] != auditViaAPI {
		t.Errorf("the Cluster's change = %+v", cluster)
	}
	if !cluster.At.Equal(time.Date(2026, 10, 13, 8, 30, 0, 123456000, time.UTC)) {
		t.Errorf("at %v", cluster.At)
	}
	if refused.User != "alice" || refused.Details["by"] != "admin" || refused.Details["refused"] != "403" ||
		refused.Details["namespace"] != "clusters" || refused.Cluster != "" || refused.What != "deleted secrets web-kubeconfig" {
		t.Errorf("the refused change = %+v", refused)
	}
	if exec.What != "created pods/exec y" || exec.User != "bob" {
		t.Errorf("the exec = %+v", exec)
	}
	if gitops.User != "system:serviceaccount:argocd:argocd-application-controller" || gitops.Cluster != "clusters/db" {
		t.Errorf("the GitOps change = %+v", gitops)
	}
	if flux.User != "system:serviceaccount:flux-system:kustomize-controller" || flux.Cluster != "clusters/cache" {
		t.Errorf("Flux's change = %+v", flux)
	}
}

func TestThePlatformNamespacesCoverTheModule(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../../management-cluster/*.tf")
	if err != nil || len(files) == 0 {
		t.Fatalf("the module's files: %v", err)
	}
	namespace := regexp.MustCompile(`namespace\s*=\s*"([a-z0-9-]+)"`)
	found := map[string]bool{"kube-system": true}
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // the module's own files
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range namespace.FindAllSubmatch(raw, -1) {
			found[string(m[1])] = true
			if !platformNamespaces[string(m[1])] {
				t.Errorf("%s installs into %s, which Activity would list as a person", filepath.Base(f), m[1])
			}
		}
	}
	for ns := range platformNamespaces {
		if !found[ns] {
			t.Errorf("%s is no namespace of the module's, so Activity leaves out whoever uses it", ns)
		}
	}
}

func TestTheAuditLogKeepsEachChangeOnce(t *testing.T) {
	t.Parallel()
	s := &Server{}
	s.init()
	at := time.Date(2026, 10, 13, 8, 30, 0, 0, time.UTC)
	entry := func(id string, after time.Duration) activityEntry {
		return activityEntry{At: at.Add(after), User: "admin", What: "changed clusters " + id, Details: map[string]string{auditVia: auditViaAPI, auditIDKey: id}}
	}
	f := newAuditFollower()
	if err := s.keepAuditEntries(f, []activityEntry{entry("b", time.Second), entry("a", 0)}); err != nil {
		t.Fatal(err)
	}
	if err := s.keepAuditEntries(f, []activityEntry{entry("b", time.Second), entry("c", 2*time.Second)}); err != nil {
		t.Fatal(err)
	}
	kept, _ := s.activityLog.since(at.Add(-time.Hour), 10, func(*activityEntry) bool { return true })
	if len(kept) != 3 || kept[0].What != "changed clusters c" || kept[2].What != "changed clusters a" {
		t.Errorf("kept %+v", kept)
	}

	s.clock = func() time.Time { return at.Add(time.Hour) }
	again := newAuditFollower()
	s.startAuditFollower(again)
	if !again.start.Equal(at.Add(time.Second)) {
		t.Errorf("a new follower starts at %v", again.start)
	}
	if err := s.keepAuditEntries(again, []activityEntry{entry("c", 2*time.Second)}); err != nil {
		t.Fatal(err)
	}
	if kept, _ := s.activityLog.since(at.Add(-time.Hour), 10, func(*activityEntry) bool { return true }); len(kept) != 3 {
		t.Errorf("a new follower kept a change twice: %+v", kept)
	}
}

var auditBase = time.Date(2026, 10, 13, 8, 30, 0, 0, time.UTC)

const apiServerA = "kube-apiserver-a"

var errConnectionLost = errors.New("connection lost")

type auditRig struct {
	api   *apiServerFake
	s     *Server
	f     *auditFollower
	out   *syncBuffer
	clock atomic.Int64
}

func newAuditRig(t *testing.T, pods ...string) *auditRig {
	t.Helper()
	r := &auditRig{api: newAPIServerFake(t, pods...), out: &syncBuffer{}, f: newAuditFollower()}
	r.clock.Store(auditBase.Add(time.Hour).UnixNano())
	r.s = r.api.server(t, r.out, func() time.Time { return time.Unix(0, r.clock.Load()).UTC() })
	t.Cleanup(r.f.stopAll)
	return r
}

func (r *auditRig) tick(t *testing.T) {
	t.Helper()
	if err := r.s.followAuditPods(t.Context(), r.f); err != nil {
		t.Fatal(err)
	}
}

func (r *auditRig) wait(t *testing.T, what string, done func(f *auditFollower) bool) {
	t.Helper()
	for {
		r.f.mu.Lock()
		ok := done(r.f)
		changed := r.f.mu.next()
		r.f.mu.release()
		if ok {
			return
		}
		select {
		case <-changed:
		case <-t.Context().Done():
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

func (r *auditRig) waitRead(t *testing.T, pod string, n int) {
	t.Helper()
	want := auditBase.Add(time.Duration(n) * time.Second)
	r.wait(t, fmt.Sprintf("%s's log read to %v", pod, want), func(f *auditFollower) bool {
		return f.pods[pod] != nil && !f.pods[pod].last.Before(want)
	})
}

func (r *auditRig) cut(t *testing.T, err error) {
	t.Helper()
	r.api.end(apiServerA, err)
	r.wait(t, "the stream to end", func(f *auditFollower) bool { return !f.pods[apiServerA].streaming() })
}

func (r *auditRig) warnings(about string) int { return strings.Count(r.out.String(), about) }

func TestAnAuditStreamOpensAgainWhereTheLastEnded(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	for n := range 20 {
		r.api.add(apiServerA, n, "")
	}
	r.tick(t)
	r.waitRead(t, apiServerA, 19)
	r.cut(t, errConnectionLost)
	r.api.add(apiServerA, 25, "late")
	r.tick(t)
	waitAuditKept(t, r.s, "created configmaps late")
	if opens := r.api.openedFrom(); len(opens) != 2 || !opens[1].Equal(auditBase.Add(19*time.Second)) {
		t.Errorf("the streams opened from %v, want the second from the last line read", opens)
	}
}

func TestAuditPositionsAreKeptPerPod(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA, "kube-apiserver-b")
	for n := range 10 {
		r.api.add(apiServerA, n, "")
	}
	for n := range 50 {
		r.api.add("kube-apiserver-b", n, "")
	}
	r.tick(t)
	r.waitRead(t, apiServerA, 9)
	r.waitRead(t, "kube-apiserver-b", 49)
	r.f.mu.Lock()
	a, b := r.f.pods[apiServerA].from, r.f.pods["kube-apiserver-b"].from
	r.f.mu.Unlock()
	if !a.Equal(auditBase.Add(9*time.Second)) || !b.Equal(auditBase.Add(49*time.Second)) {
		t.Errorf("positions = %v and %v", a, b)
	}
	r.api.add(apiServerA, 20, "behind")
	waitAuditKept(t, r.s, "created configmaps behind")
}

func TestAnAuditRotationGapIsWarnedAboutOnce(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	for n := range 10 {
		r.api.add(apiServerA, n, "")
	}
	r.tick(t)
	r.waitRead(t, apiServerA, 9)
	r.cut(t, errConnectionLost)
	r.api.rotate(apiServerA)
	r.api.add(apiServerA, 100, "")
	r.api.add(apiServerA, 101, "after")
	r.tick(t)
	waitAuditKept(t, r.s, "created configmaps after")
	r.api.add(apiServerA, 102, "")
	r.waitRead(t, apiServerA, 102)
	r.cut(t, errConnectionLost)
	r.api.add(apiServerA, 103, "")
	r.tick(t)
	r.waitRead(t, apiServerA, 103)
	if n := r.warnings("rotated"); n != 1 {
		t.Errorf("%d warnings of a rotation, want 1: %s", n, r.out)
	}
}

func (r *auditRig) ended(t *testing.T) {
	t.Helper()
	r.wait(t, "the stream to end", func(f *auditFollower) bool { return !f.pods[apiServerA].streaming() })
}

func TestARestartedAPIServerKeepsItsOldContainersLastLines(t *testing.T) {
	t.Parallel()
	const lost = "could not read all"
	for name, tc := range map[string]struct {
		change   func(t *testing.T, r *auditRig)
		kept     []string
		lost     int
		previous []time.Time
	}{
		"a restart the stream ran to its end": {
			change: func(t *testing.T, r *auditRig) {
				t.Helper()
				r.api.add(apiServerA, 10, "tail")
				r.waitRead(t, apiServerA, 10)
				r.api.restart()
				r.ended(t)
			},
			kept: []string{"c09", "fresh", "tail"},
		},
		"a restart after the stream was cut": {
			change: func(t *testing.T, r *auditRig) {
				t.Helper()
				r.cut(t, errConnectionLost)
				r.api.add(apiServerA, 10, "tail")
				r.api.restart()
			},
			kept: []string{"c09", "fresh", "tail"}, previous: []time.Time{auditBase.Add(9 * time.Second)},
		},
		"a restart whose previous log is gone": {
			change: func(t *testing.T, r *auditRig) {
				t.Helper()
				r.cut(t, errConnectionLost)
				r.api.add(apiServerA, 10, "tail")
				r.api.restart()
				r.api.forgetPrevious()
			},
			kept: []string{"c09", "fresh"}, lost: 1, previous: []time.Time{auditBase.Add(9 * time.Second)},
		},
		"two restarts after the stream was cut": {
			change: func(t *testing.T, r *auditRig) {
				t.Helper()
				r.cut(t, errConnectionLost)
				r.api.add(apiServerA, 10, "tail")
				r.api.restart()
				r.api.add(apiServerA, 0, "between")
				r.api.restart()
			},
			kept: []string{"between", "c09", "fresh"}, lost: 1, previous: []time.Time{{}},
		},
		"a new pod after the old log ended": {
			change: func(t *testing.T, r *auditRig) {
				t.Helper()
				r.cut(t, nil)
				r.api.pod(apiServerA, func(p *corev1.Pod) { p.UID = "replacement" })
				r.api.rotate(apiServerA)
			},
			kept: []string{"c09", "fresh"},
		},
		"a new pod after the stream was cut": {
			change: func(t *testing.T, r *auditRig) {
				t.Helper()
				r.cut(t, errConnectionLost)
				r.api.pod(apiServerA, func(p *corev1.Pod) { p.UID = "replacement" })
				r.api.rotate(apiServerA)
			},
			kept: []string{"c09", "fresh"}, lost: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newAuditRig(t, apiServerA)
			for n := range 9 {
				r.api.add(apiServerA, n, "")
			}
			r.api.add(apiServerA, 9, "c09")
			r.tick(t)
			r.waitRead(t, apiServerA, 9)
			tc.change(t, r)
			r.api.add(apiServerA, 1, "fresh")
			r.tick(t)
			want := make([]string, 0, len(tc.kept))
			for _, id := range tc.kept {
				want = append(want, "created configmaps "+id)
			}
			waitAuditKept(t, r.s, want...)
			r.tick(t)
			if n := r.warnings(lost); n != tc.lost {
				t.Errorf("%d warnings of lines lost, want %d: %s", n, tc.lost, r.out)
			}
			if got := r.api.previousFrom(); !slices.EqualFunc(got, tc.previous, time.Time.Equal) {
				t.Errorf("the previous log was read from %v, want %v", got, tc.previous)
			}
			if opens := r.api.openedFrom(); len(opens) != 2 || !opens[1].IsZero() {
				t.Errorf("the current logs were read from %v, want the new one from its start", opens)
			}
		})
	}
}

func TestAnAPIServerMetAfterARestartKeepsItsOldContainersLines(t *testing.T) {
	t.Parallel()
	const lost = "could not read all"
	for name, tc := range map[string]struct {
		change   func(r *auditRig)
		kept     []string
		previous int
	}{
		"a previous log with the change": {
			change: func(r *auditRig) { r.api.restart() },
			kept:   []string{"fresh", "old"}, previous: 1,
		},
		"no previous log": {
			change: func(r *auditRig) {
				r.api.restart()
				r.api.forgetPrevious()
			},
			kept: []string{"fresh"}, previous: 1,
		},
		"the new log rotated right after the restart": {
			change: func(r *auditRig) {
				r.api.restart()
				r.api.addThenRotate(apiServerA, 2, "rotated")
			},
			kept: []string{"fresh", "old"}, previous: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newAuditRig(t, apiServerA)
			for n := range 9 {
				r.api.add(apiServerA, n, "")
			}
			r.api.add(apiServerA, 9, "old")
			tc.change(r)
			r.api.add(apiServerA, 10, "fresh")
			r.tick(t)
			want := make([]string, 0, len(tc.kept))
			for _, id := range tc.kept {
				want = append(want, "created configmaps "+id)
			}
			waitAuditKept(t, r.s, want...)
			if got := r.api.previousFrom(); len(got) != tc.previous || (len(got) > 0 && got[0].IsZero()) {
				t.Errorf("the previous log was read from %v, want %d read from the follower's start", got, tc.previous)
			}
			if n := r.warnings(lost) + r.warnings("rotated"); n != 0 {
				t.Errorf("%d warnings of lines lost, want none: %s", n, r.out)
			}
		})
	}
}

func (r *auditRig) runFollower(t *testing.T, every time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.s.followAuditLog(ctx, every)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func (r *auditRig) waitRounds(t *testing.T, n int64) {
	t.Helper()
	for range 300 {
		if f := r.s.auditFollower.Load(); f != nil && f.rounds.Load() >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("waited in vain for %d rounds of the follower", n)
}

func TestTheAuditLogIsFollowedAtOnceWhenTheClusterAppears(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	kube := r.s.currentKube()
	r.s.activeKube.Store(nil)
	r.runFollower(t, time.Hour)
	r.waitRounds(t, 1)
	if r.s.followsAuditLog() {
		t.Fatal("the audit log is followed without a management cluster")
	}
	r.api.add(apiServerA, 1, "early")
	r.s.setKube(kube)
	waitAuditKept(t, r.s, "created configmaps early")
	for range 300 {
		if r.s.followsAuditLog() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !r.s.followsAuditLog() {
		t.Fatal("the interface does not say it follows the log")
	}
	r.api.add(apiServerA, 2, "after")
	waitAuditKept(t, r.s, "created configmaps after", "created configmaps early")
}

func TestAFailedAuditAttachIsRetriedByTheTick(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	reach := r.s.NewClientset
	var tries atomic.Int64
	r.s.NewClientset = func() (kubernetes.Interface, error) {
		if tries.Add(1) == 1 {
			return nil, errConnectionLost
		}
		return reach()
	}
	r.api.add(apiServerA, 1, "retried")
	r.runFollower(t, 50*time.Millisecond)
	waitAuditKept(t, r.s, "created configmaps retried")
	if tries.Load() < 2 {
		t.Errorf("the API servers were reached %d times, want the tick to try again", tries.Load())
	}
}

func TestAnAuditLineIsNeverKeptTwice(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	for n := range 30 {
		r.api.add(apiServerA, n, "")
		if n%3 == 0 {
			r.api.add(apiServerA, n, fmt.Sprintf("c%02d", n))
		}
	}
	r.tick(t)
	r.api.add(apiServerA, 30, "c30")
	r.waitRead(t, apiServerA, 30)
	for n := 31; n < 33; n++ {
		r.cut(t, errConnectionLost)
		r.tick(t)
		r.api.add(apiServerA, n, "")
		r.waitRead(t, apiServerA, n)
	}
	want := []string{"created configmaps c30"}
	for n := 0; n < 30; n += 3 {
		want = append(want, fmt.Sprintf("created configmaps c%02d", n))
	}
	slices.Sort(want)
	waitAuditKept(t, r.s, want...)
}

func TestAQuietAuditStreamOpensAgain(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	r.api.add(apiServerA, 0, "")
	r.tick(t)
	r.waitRead(t, apiServerA, 0)
	r.tick(t)
	if opens := r.api.openedFrom(); len(opens) != 1 {
		t.Fatalf("a live stream was opened again: %v", opens)
	}
	r.clock.Add(int64(auditQuiet))
	r.tick(t)
	r.wait(t, "the stream to open again", func(*auditFollower) bool { return len(r.api.openedFrom()) == 2 })
	r.api.add(apiServerA, 1, "after")
	waitAuditKept(t, r.s, "created configmaps after")
	if opens := r.api.openedFrom(); len(opens) != 2 || r.warnings("no line") != 1 {
		t.Errorf("the streams opened from %v, with %d warnings of a quiet stream", opens, r.warnings("no line"))
	}
}

func TestAHungCallDoesNotKeepAQuietAuditStreamOpen(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	r.api.add(apiServerA, 0, "")
	r.tick(t)
	r.waitRead(t, apiServerA, 0)
	var hang atomic.Bool
	release := make(chan struct{})
	var bound atomic.Int64
	inner, ok := r.s.Kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fake client does not watch")
	}
	r.s.setKube(interceptor.NewClient(inner, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if dl, ok := ctx.Deadline(); ok {
				bound.Store(int64(time.Until(dl)))
			}
			if hang.Load() {
				<-release
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}))
	hang.Store(true)
	r.clock.Add(int64(auditQuiet + auditFollowEvery))
	round := make(chan error, 1)
	go func() { round <- r.s.followAuditPods(t.Context(), r.f) }()
	timeout := time.After(5 * time.Second)
	for {
		r.f.mu.Lock()
		streaming := r.f.pods[apiServerA].streaming()
		changed := r.f.mu.next()
		r.f.mu.release()
		if !streaming {
			break
		}
		select {
		case <-changed:
		case <-timeout:
			close(release)
			t.Fatal("the quiet stream stayed open while a call to the management cluster hung")
		}
	}
	close(release)
	if err := <-round; err != nil {
		t.Fatal(err)
	}
	r.wait(t, "the stream to open again", func(*auditFollower) bool { return len(r.api.openedFrom()) == 2 })
	if b := time.Duration(bound.Load()); b <= 0 || b > auditCallBound {
		t.Errorf("the call had %v to run, want at most %v", b, auditCallBound)
	}
}

func TestSwitchingTheAuditLogOffEndsItsStreams(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	r.api.add(apiServerA, 0, "")
	r.tick(t)
	r.waitRead(t, apiServerA, 0)
	off := &corev1.ConfigMap{}
	if err := r.s.Kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: interfaceConfigMap}, off); err != nil {
		t.Fatal(err)
	}
	off.Data[apiAuditLogKey] = "false"
	if err := r.s.Kube.Update(t.Context(), off); err != nil {
		t.Fatal(err)
	}
	r.tick(t)
	r.f.mu.Lock()
	streaming := r.f.pods[apiServerA].streaming()
	r.f.mu.Unlock()
	if streaming {
		t.Error("a stream still follows the API server's log with the audit log off")
	}
}

func TestTheAuditLogIsReadOnlyWhenWritten(t *testing.T) {
	t.Parallel()
	on := &corev1.ConfigMap{Data: map[string]string{apiAuditLogKey: "true"}}
	on.Namespace, on.Name = "kubehenge-system", interfaceConfigMap
	for _, tc := range []struct {
		kube *fake.ClientBuilder
		want bool
	}{
		{fake.NewClientBuilder(), false},
		{fake.NewClientBuilder().WithObjects(on), true},
	} {
		got, err := auditLogOn(t.Context(), tc.kube.Build(), "kubehenge-system")
		if err != nil || got != tc.want {
			t.Errorf("auditLogOn = %v, %v, want %v", got, err, tc.want)
		}
	}
}

func applianceWithARun(t *testing.T, record string) *appliance.Appliance {
	t.Helper()
	a := &appliance.Appliance{Dir: t.TempDir()}
	err := os.MkdirAll(filepath.Join(a.Dir, "management"), 0o750)
	if err == nil {
		err = os.WriteFile(filepath.Join(a.Dir, "management", "last-apply.json"), []byte(record), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	a.LoadLast()
	return a
}

func TestTheAuditLogLeavesOutWhatARunWroteItself(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, apiServerA)
	r.s.Appliance = applianceWithARun(t, `{"kind":"apply","state":"succeeded","started":"2026-10-13T08:00:00Z","finished":"2026-10-13T09:00:00Z"}`)
	const own, other, node = "127.0.0.1", "10.0.0.9", "::1"
	during, later := "2026-10-13T08:30:00Z", "2026-10-13T11:00:00Z"
	for _, c := range []struct{ name, user, agent, from, at string }{
		{"run-helm", "admin", "terraform-provider-helm/v0.0.0", own, during},
		{"run-manifests", "admin", "Go-http-client/2.0", own, during},
		{"run-kubehenge", "admin", "kubehenge/v0.0.0", own, during},
		{"talos-itself", "admin", "Talos/v1.14.9", node, during},
		{"kubectl-on-the-appliance", "admin", "kubectl/v1.35.0", own, during},
		{"admin-elsewhere", "admin", "Go-http-client/2.0", other, during},
		{"after-the-run", "admin", "terraform-provider-helm/v0.0.0", own, later},
		{"another-person", "bob", "Go-http-client/2.0", own, during},
		{"admin-on-the-node", "admin", "kubectl/v1.35.0", node, during},
		{"claims-to-be-the-run", "admin", "terraform-provider-helm/v0.0.0", own + `","` + other, during},
		{"claims-to-be-talos", "admin", "Talos/v1.14.9", node + `","` + other, during},
	} {
		line := `{"kind":"Event","auditID":"` + c.name + `","stage":"ResponseComplete","verb":"patch","user":{"username":"` + c.user +
			`"},"userAgent":"` + c.agent + `","sourceIPs":["` + c.from + `"],"stageTimestamp":"` + c.at +
			`","objectRef":{"resource":"configmaps","namespace":"kube-system","name":"` + c.name + `"}}`
		if err := r.s.auditLine(t.Context(), r.f, apiServerA, &auditPod{}, auditBase, []byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	kept, err := r.s.activityLog.since(time.Time{}, 20, func(*activityEntry) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(kept))
	for i := range kept {
		got = append(got, strings.TrimPrefix(kept[i].What, "changed configmaps "))
	}
	slices.Sort(got)
	want := []string{
		"admin-elsewhere", "admin-on-the-node", "after-the-run", "another-person",
		"claims-to-be-talos", "claims-to-be-the-run", "kubectl-on-the-appliance",
	}
	if !slices.Equal(got, want) {
		t.Errorf("kept %v, want %v", got, want)
	}
}

func TestTheWholeLogOfALongRunCanBeRead(t *testing.T) {
	t.Parallel()
	lines := make([]string, 600)
	for i := range lines {
		lines[i] = fmt.Sprintf(`"line %d"`, i)
	}
	h := newHarness(t)
	h.server.Appliance = applianceWithARun(t, `{"kind":"apply","state":"failed","log":[`+strings.Join(lines, ",")+`]}`)
	b := h.browser()
	b.signIn("admin@pve")
	if got := b.do("GET", "/api/setup", "").Body.String(); strings.Contains(got, `"line 99"`) {
		t.Errorf("the page is sent the whole log on every look: %s", got)
	}
	if got := b.do("GET", "/api/setup?log=all", "").Body.String(); !strings.Contains(got, `"line 0"`) || strings.Contains(got, `"lines":`) {
		t.Errorf("asked for the whole log: %s", got)
	}
}
