package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

type memoryCounter struct {
	mu sync.Mutex
	n  uint64
}

func (c *memoryCounter) Kept(context.Context) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n, nil
}

func (c *memoryCounter) Keep(_ context.Context, n uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n = max(c.n, n)
	return nil
}

type asking struct {
	*harness

	key       client.ObjectKey
	dir, keys string
	counter   memoryCounter
	grant     assist.Grant
	admin     *browser
}

// newAsking is a cluster, an assistant of the administrator's and the administrator signed in.
func newAsking(t *testing.T, state assist.State, actions ...string) *asking {
	t.Helper()
	h, key := previewHarness(t, nil)
	a := &asking{harness: h, key: key, dir: t.TempDir(), keys: t.TempDir()}
	a.restart(t)
	ban := &corev1.ConfigMap{Namespace: h.server.ClassNamespace, Name: assistantsConfigMap}
	if err := h.kube.Create(t.Context(), ban); err != nil {
		t.Fatal(err)
	}
	switches := map[string]assist.State{}
	for _, name := range actions {
		switches[name] = state
	}
	g, _, err := h.server.grants.Add(t.Context(), &assist.NewGrant{
		Person: "admin@pve", Name: "laptop", Made: assist.ByKey, PVEToken: "admin@pve!assistant=secret",
		Switches: switches, Ends: h.clock.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.grant, a.admin = g, h.browser()
	a.admin.signIn("admin@pve")
	return a
}

func (a *asking) restart(t *testing.T) {
	t.Helper()
	store, err := assist.NewStore(a.dir, a.keys, &a.counter)
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(a.server.now)
	a.server.grants = store
}

func (a *asking) args() *assist.Args {
	return &assist.Args{Namespace: a.key.Namespace, Cluster: a.key.Name}
}

// silence asks for the cluster's alerts to be silenced for an hour.
func (a *asking) silence(t *testing.T) assist.Request {
	t.Helper()
	args := a.args()
	until, err := json.Marshal(silenceRequest{Until: a.clock.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	args.Body = until
	q, err := a.server.AskChange(t.Context(), a.grant.ID, "silence_alerts", args, "noisy")
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (a *asking) cluster(t *testing.T) *clusterv1.Cluster {
	t.Helper()
	c := &clusterv1.Cluster{}
	if err := a.kube.Get(t.Context(), a.key, c); err != nil {
		t.Fatal(err)
	}
	return c
}

func (a *asking) annotate(t *testing.T, name, value string) {
	t.Helper()
	c := a.cluster(t)
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[name] = value
	if err := a.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func (a *asking) silenced(t *testing.T) bool {
	t.Helper()
	return a.cluster(t).Annotations[provisioner.SilenceAnnotation] != ""
}

func (a *asking) state(t *testing.T, id string) assist.RequestState {
	t.Helper()
	q, err := a.server.grants.Request(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return q.State
}

func approvePath(id string) string { return "/api/assistants/requests/" + id + "/approve" }

func TestAnApprovedChangeRuns(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	if q.State != assist.Waiting || a.silenced(t) {
		t.Fatal(q.State, "before approval")
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"note":"fine"}`), http.StatusOK)
	got, err := a.server.AwaitRequest(t.Context(), a.grant.ID, q.ID)
	if err != nil || got.State != assist.Done || got.By != "admin@pve" || got.Note != "fine" || !a.silenced(t) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestFiftyApprovalsRunAChangeOnce(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	var ran atomic.Int32
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() {
			switch rec := a.admin.do("POST", approvePath(q.ID), `{}`); rec.Code {
			case http.StatusOK:
				ran.Add(1)
			case http.StatusConflict:
			default:
				t.Error(rec.Code, rec.Body)
			}
		})
	}
	all.Wait()
	if ran.Load() != 1 || a.state(t, q.ID) != assist.Done {
		t.Fatal(ran.Load(), "approvals ran")
	}
}

func TestAChangedObjectMakesARequestOutOfDate(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	a.annotate(t, "example.com/touched", "yes")
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusOK)
	if a.state(t, q.ID) != assist.Outdated || a.silenced(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

func TestAReadOnlyMarkRefusesAndStoresNothing(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "pause_or_resume_cluster")
	a.annotate(t, assist.ReadOnlyAnnotation, "true")
	if _, err := a.server.AskChange(t.Context(), a.grant.ID, "pause_or_resume_cluster", a.args(), ""); err == nil {
		t.Fatal("a marked cluster takes a change")
	}
	if all, err := a.server.grants.Requests(t.Context()); err != nil || len(all) != 0 {
		t.Fatal(all, err)
	}
}

func TestAGrantEndedWhileWaitingRunsNothing(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	if _, err := a.server.grants.End(t.Context(), a.grant.ID); err != nil {
		t.Fatal(err)
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusConflict)
	if a.state(t, q.ID) != assist.Cancelled || a.silenced(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

func TestAGrantEndedAfterTheClaimRunsNothing(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	store := a.server.grants
	claimed, err := store.Claim(t.Context(), q.ID, "admin@pve", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.End(t.Context(), a.grant.ID); err != nil {
		t.Fatal(err)
	}
	got, err := a.server.act(t.Context(), store, &claimed, previewUser(t, a.harness, "admin@pve"), true)
	if err != nil || got.State != assist.Cancelled || a.silenced(t) {
		t.Fatal(got.State, err)
	}
}

func TestAChangeCutOffByARestartIsNotRepeated(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	if _, err := a.server.grants.Claim(t.Context(), q.ID, "admin@pve", ""); err != nil {
		t.Fatal(err)
	}
	a.restart(t)
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusConflict)
	if a.state(t, q.ID) != assist.Unknown || a.silenced(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

func TestAnAllowedChangeRunsAtOnce(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed, "pause_or_resume_cluster")
	q, err := a.server.AskChange(t.Context(), a.grant.ID, "pause_or_resume_cluster", a.args(), "")
	if err != nil || q.State != assist.Done || q.By != "" {
		t.Fatalf("%+v %v", q, err)
	}
	if c := a.cluster(t); c.Spec.Paused == nil || !*c.Spec.Paused {
		t.Fatal("not paused")
	}
}

func TestTheWrongToolIsAnsweredWithTheRightOnes(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "add_nodes")
	args := a.args()
	args.Body = []byte(`{"paused":true}`)
	_, err := a.server.AskChange(t.Context(), a.grant.ID, "add_nodes", args, "")
	if err == nil || !strings.Contains(err.Error(), "pause_or_resume_cluster") {
		t.Fatal(err)
	}
}

func TestDeletingAClusterAsksForFreshProofAndItsName(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "delete_cluster")
	q, err := a.server.AskChange(t.Context(), a.grant.ID, "delete_cluster", a.args(), "")
	if err != nil {
		t.Fatal(err)
	}
	a.clock = a.clock.Add(freshFor)
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"confirm":"one"}`), http.StatusForbidden)
	a.admin.signIn("admin@pve")
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"confirm":"two"}`), http.StatusUnprocessableEntity)
	a.annotate(t, provisioner.TalosUpgradingAnnotation, "v1.34.1")
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"confirm":"one"}`), http.StatusConflict)
	if a.state(t, q.ID) != assist.Waiting {
		t.Fatal("a busy cluster ends the request", a.state(t, q.ID))
	}
}

func TestWhoMaySeeAndDecideARequest(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	viewer := a.browser()
	viewer.signIn("viewer@pve")
	if rec := viewer.do("GET", "/api/assistants/requests", ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), q.ID) {
		t.Fatal("a viewer sees it", rec.Code, rec.Body)
	}
	expect(t, viewer.do("POST", approvePath(q.ID), `{}`), http.StatusNotFound)
	token := &browser{h: a.harness, token: "admin@pve!ci=secret"} //nolint:gosec // the fake accounts' own
	expect(t, token.do("POST", approvePath(q.ID), `{}`), http.StatusForbidden)
	rec := token.do("POST", "/api/assistants/requests/"+q.ID+"/refuse", `{"note":"not now"}`)
	expect(t, rec, http.StatusOK)
	var got requestView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.State != assist.Refused || got.Note != "not now" || got.Title == "" || a.silenced(t) {
		t.Fatalf("%+v", got)
	}
}

func TestAWaitingRequestCanBeWithdrawn(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	if _, err := a.server.WithdrawRequest(t.Context(), "another", q.ID); err == nil {
		t.Fatal("another assistant withdraws it")
	}
	expect(t, a.admin.do("POST", "/api/assistants/requests/"+q.ID+"/withdraw", ""), http.StatusOK)
	if got := a.state(t, q.ID); got != assist.Withdrawn {
		t.Fatal(got)
	}
}

type heardTarget struct{}

func (heardTarget) Kind() string                               { return "heard" }
func (heardTarget) Send(context.Context, *notify.Notice) error { return nil }

func TestAWaitingRequestIsTold(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	a.server.notifier.targets = []notify.Target{heardTarget{}}
	q := a.silence(t)
	keys := []string{}
	for _, p := range a.server.notifier.state.Queue {
		keys = append(keys, p.Notice.Key)
	}
	if !slices.Equal(keys, []string{"request/" + q.ID}) {
		t.Fatal(keys)
	}
}

func TestAnUpgradeToTheRunningReleaseIsDone(t *testing.T) {
	t.Parallel()
	q := assist.Request{Action: upgradeAppliance, State: assist.Unknown, Args: []byte(`{"version":"` + release.Version + `"}`)}
	(&Server{}).outcomeOf(&q)
	if q.State != assist.Done {
		t.Fatal(q.State)
	}
}
