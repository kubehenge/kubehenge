package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var silenceNow = time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)

func TestSilenceValueRules(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value string
		ok    bool
	}{
		"an end time":           {silenceNow.Add(time.Hour).Format(time.RFC3339), true},
		"the change":            {SilenceChange, true},
		"an end time past":      {silenceNow.Add(-time.Hour).Format(time.RFC3339), true},
		"exactly seven days":    {silenceNow.Add(MaxSilence).Format(time.RFC3339), true},
		"more than seven days":  {silenceNow.Add(MaxSilence + time.Minute).Format(time.RFC3339), false},
		"a duration":            {"4h", false},
		"empty":                 {"", false},
		"a date without a time": {"2026-03-05", false},
	} {
		if err := CheckSilence(tc.value, silenceNow); (err == nil) != tc.ok {
			t.Errorf("%s: got %v, want ok %v", name, err, tc.ok)
		}
	}
}

func TestSilenceAnnotationsAreCheckedWhenTheyChange(t *testing.T) {
	t.Parallel()
	far := map[string]string{SilenceAnnotation: silenceNow.Add(MaxSilence * 2).Format(time.RFC3339)}
	if errs := ValidateSilence(nil, far, silenceNow); len(errs) != 1 {
		t.Errorf("a new silence too far ahead: %v", errs)
	}
	// An end time that was fine when set is not refused again as the other annotations change.
	if errs := ValidateSilence(far, far, silenceNow); len(errs) != 0 {
		t.Errorf("an unchanged silence refused: %v", errs)
	}
	if errs := ValidateSilence(nil, map[string]string{AutoSilenceAnnotation: "maybe"}, silenceNow); len(errs) != 1 {
		t.Errorf("auto-silence maybe: %v", errs)
	}
	if errs := ValidateSilence(nil, map[string]string{AutoSilenceAnnotation: "false"}, silenceNow); len(errs) != 0 {
		t.Errorf("auto-silence false refused: %v", errs)
	}
}

func TestClusterValidatorRefusesASilenceTooFarAhead(t *testing.T) {
	t.Parallel()
	c := cluster()
	c.Annotations = map[string]string{SilenceAnnotation: "tomorrow"}
	if errs := validateClusterSilence(nil, c, silenceNow); len(errs) != 1 {
		t.Errorf("got %v", errs)
	}
	m := &clusterv1.Machine{Name: "m", Annotations: map[string]string{SilenceAnnotation: silenceNow.Add(MaxSilence * 2).Format(time.RFC3339)}}
	a := &MachineAdmission{Hooks: &Hooks{Now: func() time.Time { return silenceNow }}}
	if _, err := a.ValidateCreate(context.Background(), m); err == nil {
		t.Error("a Machine's silence too far ahead was accepted")
	}
	m.Annotations[SilenceAnnotation] = SilenceChange
	if _, err := a.ValidateUpdate(context.Background(), &clusterv1.Machine{Name: "m"}, m); err != nil {
		t.Errorf("a Machine's silence for the change refused: %v", err)
	}
}

func TestOnlyTheChangeRunSilencesItsMachines(t *testing.T) {
	t.Parallel()
	leaving := silenceMachine("web-cp-1", "node-1")
	leaving.Finalizers, leaving.DeletionTimestamp = []string{"x"}, &metav1.Time{Time: silenceNow.Add(-time.Minute)}
	steady := silenceMachine("web-w-1", "node-2")
	all := []clusterv1.Machine{*leaving, *steady}
	c := cluster()
	if _, ok := MachineSilence(c, steady, all, silenceNow); ok {
		t.Error("a steady machine is silenced by a change next to it")
	}
	if s, ok := MachineSilence(c, leaving, all, silenceNow); !ok || !s.Change || !s.Auto {
		t.Errorf("the machine being deleted: %+v %v", s, ok)
	}
	c.Annotations = map[string]string{AutoSilenceAnnotation: "false"}
	if _, ok := MachineSilence(c, leaving, all, silenceNow); ok {
		t.Error("auto-silence false still silences")
	}
	stuck := silenceMachine("web-w-2", "node-3")
	stuck.Finalizers, stuck.DeletionTimestamp = []string{"x"}, &metav1.Time{Time: silenceNow.Add(-3 * time.Hour)}
	if _, ok := MachineSilence(cluster(), stuck, []clusterv1.Machine{*stuck}, silenceNow); ok {
		t.Error("a machine stuck deleting for hours stays silenced")
	}
}

func silenceMachine(name, node string) *clusterv1.Machine {
	return &clusterv1.Machine{
		Name: name, Namespace: "team-a", Labels: map[string]string{clusterv1.ClusterNameLabel: "web"},
		CreationTimestamp: metav1.NewTime(silenceNow.Add(-24 * time.Hour)),
		Status:            clusterv1.MachineStatus{NodeRef: clusterv1.MachineNodeReference{Name: node}},
	}
}

// fakeAlertmanager keeps silences in memory as Alertmanager does, with IDs of its own.
type fakeAlertmanager struct {
	byID    map[string]alertmanagerSilence
	next    int
	down    error
	created int
}

func (f *fakeAlertmanager) silences(context.Context) ([]alertmanagerSilence, error) {
	if f.down != nil {
		return nil, f.down
	}
	out := make([]alertmanagerSilence, 0, len(f.byID))
	for id := range f.byID {
		out = append(out, f.byID[id])
	}
	return out, nil
}

func (f *fakeAlertmanager) set(_ context.Context, s *alertmanagerSilence) (string, error) {
	if f.down != nil {
		return "", f.down
	}
	if f.byID == nil {
		f.byID = map[string]alertmanagerSilence{}
	}
	if s.ID == "" {
		f.next++
		f.created++
		s.ID = fmt.Sprintf("silence-%d", f.next)
	}
	f.byID[s.ID] = *s
	return s.ID, nil
}

func (f *fakeAlertmanager) expire(_ context.Context, id string) error {
	if f.down != nil {
		return f.down
	}
	s := f.byID[id]
	s.Status.State = silenceExpired
	f.byID[id] = s
	return nil
}

// active are the silences that still hold, by comment.
func (f *fakeAlertmanager) active() map[string]alertmanagerSilence {
	out := map[string]alertmanagerSilence{}
	for id := range f.byID {
		if s := f.byID[id]; s.Status.State != silenceExpired {
			out[s.Comment] = s
		}
	}
	return out
}

type silenceFixture struct {
	kube client.Client
	am   *fakeAlertmanager
	now  time.Time
}

func newSilenceFixture(t *testing.T, objects ...client.Object) *silenceFixture {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return &silenceFixture{
		kube: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
		am:   &fakeAlertmanager{}, now: silenceNow,
	}
}

// restart is a new reconciler over the same cluster and Alertmanager, as after the controller restarts.
func (f *silenceFixture) restart() *SilenceReconciler {
	return &SilenceReconciler{
		Client: f.kube, ClassNamespace: "kubehenge-system", Now: func() time.Time { return f.now },
		Alertmanagers: func(context.Context, *clusterv1.Cluster) (AlertmanagerAPI, bool, error) { return f.am, true, nil },
	}
}

func (*silenceFixture) reconcile(t *testing.T, r *SilenceReconciler) ctrl.Result {
	t.Helper()
	req := ctrl.Request{}
	req.Namespace, req.Name = "team-a", "web"
	result, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("Reconcile returned %v", err)
	}
	return result
}

func (f *silenceFixture) annotation(t *testing.T, obj client.Object, key string) string {
	t.Helper()
	if err := f.kube.Get(context.Background(), client.ObjectKeyFromObject(obj), obj); err != nil {
		t.Fatal(err)
	}
	return obj.GetAnnotations()[key]
}

func monitoredCluster(annotations map[string]string) *clusterv1.Cluster {
	c := withAddons(cluster(), map[string]string{monitoringAddon: `{"enabled":true}`})
	c.Annotations = annotations
	return c
}

func TestARestartKeepsItsSilenceAndMakesNoSecond(t *testing.T) {
	t.Parallel()
	c := monitoredCluster(map[string]string{SilenceAnnotation: silenceNow.Add(2 * time.Hour).Format(time.RFC3339)})
	f := newSilenceFixture(t, c)
	f.reconcile(t, f.restart())
	if len(f.am.active()) != 1 || f.annotation(t, c, SilenceIDAnnotation) == "" {
		t.Fatalf("silences %v, id %q", f.am.active(), f.annotation(t, c, SilenceIDAnnotation))
	}
	f.reconcile(t, f.restart())
	// The controller stopped before it kept the ID: the silence is found by its comment.
	if err := f.kube.Get(context.Background(), client.ObjectKeyFromObject(c), c); err != nil {
		t.Fatal(err)
	}
	delete(c.Annotations, SilenceIDAnnotation)
	if err := f.kube.Update(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, f.restart())
	if f.am.created != 1 || len(f.am.active()) != 1 {
		t.Errorf("created %d silences, active %v", f.am.created, f.am.active())
	}
	if f.annotation(t, c, SilenceIDAnnotation) == "" {
		t.Error("the silence's ID was not kept again")
	}
}

func TestTheSilenceMatchesAndEndsAsTheAnnotationSays(t *testing.T) {
	t.Parallel()
	until := silenceNow.Add(2 * time.Hour)
	c := monitoredCluster(map[string]string{SilenceAnnotation: until.Format(time.RFC3339)})
	m := silenceMachine("web-w-1", "node-1")
	m.Annotations = map[string]string{SilenceAnnotation: until.Format(time.RFC3339)}
	f := newSilenceFixture(t, c, m)
	f.reconcile(t, f.restart())
	got := f.am.active()
	if len(got) != 2 {
		t.Fatalf("silences %v", got)
	}
	cluster := got[silenceCommentPrefix+SilenceAnnotation+" on cluster team-a/web"]
	node := got[silenceCommentPrefix+SilenceAnnotation+" on machine web-w-1"]
	if cluster.CreatedBy != "kubehenge" || !cluster.EndsAt.Equal(until) || len(cluster.Matchers) != 1 {
		t.Errorf("cluster silence %+v", cluster)
	}
	if len(node.Matchers) != 1 || node.Matchers[0].Name != "node" || node.Matchers[0].Value != "node-1" {
		t.Errorf("node silence %+v", node)
	}
	if f.annotation(t, m, SilenceIDAnnotation) == "" {
		t.Error("the machine's silence ID was not kept")
	}
	// Taking the annotation away expires it at once.
	if err := f.kube.Get(context.Background(), client.ObjectKeyFromObject(c), c); err != nil {
		t.Fatal(err)
	}
	delete(c.Annotations, SilenceAnnotation)
	if err := f.kube.Update(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, f.restart())
	if left := f.am.active(); len(left) != 1 {
		t.Errorf("after unsilencing the cluster: %v", left)
	}
	if f.annotation(t, c, SilenceIDAnnotation) != "" {
		t.Error("the cluster kept its silence ID")
	}
}

func TestASilenceOnADeletedMachineIsExpired(t *testing.T) {
	t.Parallel()
	c := monitoredCluster(nil)
	m := silenceMachine("web-w-1", "node-1")
	m.Annotations = map[string]string{SilenceAnnotation: silenceNow.Add(time.Hour).Format(time.RFC3339)}
	f := newSilenceFixture(t, c, m)
	f.reconcile(t, f.restart())
	if len(f.am.active()) != 1 {
		t.Fatalf("silences %v", f.am.active())
	}
	if err := f.kube.Delete(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, f.restart())
	if left := f.am.active(); len(left) != 0 {
		t.Errorf("still silenced: %v", left)
	}
}

func TestAClusterWithoutMonitoringSilencesHealthOnly(t *testing.T) {
	t.Parallel()
	c := cluster()
	c.Annotations = map[string]string{SilenceAnnotation: silenceNow.Add(time.Hour).Format(time.RFC3339)}
	f := newSilenceFixture(t, c)
	r := f.restart()
	r.Alertmanagers = func(context.Context, *clusterv1.Cluster) (AlertmanagerAPI, bool, error) {
		t.Error("Alertmanager asked for in a cluster without monitoring")
		return nil, false, errors.New("none")
	}
	f.reconcile(t, r)
	if f.am.created != 0 {
		t.Error("a silence was made")
	}
}

func TestAnAlertmanagerThatDoesNotAnswerIsRetriedWithBackoff(t *testing.T) {
	t.Parallel()
	c := monitoredCluster(map[string]string{SilenceAnnotation: silenceNow.Add(time.Hour).Format(time.RFC3339)})
	f := newSilenceFixture(t, c)
	f.am.down = errors.New("connection refused")
	r := f.restart()
	waits := make([]time.Duration, 0, 8)
	for range 8 {
		waits = append(waits, f.reconcile(t, r).RequeueAfter)
	}
	if waits[0] != silenceBackoffFirst || waits[1] != 2*silenceBackoffFirst {
		t.Errorf("waits %v do not double from %v", waits, silenceBackoffFirst)
	}
	if waits[7] != silenceBackoffMost {
		t.Errorf("the wait %v does not stop at %v", waits[7], silenceBackoffMost)
	}
	f.am.down = nil
	if result := f.reconcile(t, r); result.RequeueAfter == 0 || len(f.am.active()) != 1 {
		t.Errorf("no silence once it answers: %v %v", result, f.am.active())
	}
	if r.failures[client.ObjectKeyFromObject(c)] != 0 {
		t.Error("the failures were not forgotten")
	}
}

func TestASilenceEndingInThePastIsIgnored(t *testing.T) {
	t.Parallel()
	c := monitoredCluster(map[string]string{SilenceAnnotation: silenceNow.Add(-time.Minute).Format(time.RFC3339)})
	f := newSilenceFixture(t, c)
	f.reconcile(t, f.restart())
	if f.am.created != 0 {
		t.Error("a silence was made for an end time in the past")
	}
}

func TestTheChangeRunsSilenceEndsWithTheRunEvenAfterARestart(t *testing.T) {
	t.Parallel()
	c := monitoredCluster(nil)
	leaving := silenceMachine("web-cp-1", "node-1")
	leaving.Finalizers, leaving.DeletionTimestamp = []string{"x"}, &metav1.Time{Time: silenceNow.Add(-time.Minute)}
	f := newSilenceFixture(t, c, leaving)
	result := f.reconcile(t, f.restart())
	got := f.am.active()
	auto := got[silenceCommentPrefix+AutoSilenceAnnotation+" on machine web-cp-1"]
	if len(got) != 1 || !auto.EndsAt.Equal(silenceNow.Add(changeSilenceFor)) {
		t.Fatalf("silences %v", got)
	}
	if result.RequeueAfter != silenceRenewal {
		t.Errorf("renewal after %v", result.RequeueAfter)
	}
	// Renewed while the run lasts.
	f.now = f.now.Add(10 * time.Minute)
	f.reconcile(t, f.restart())
	if f.am.created != 1 {
		t.Errorf("made %d silences, want the one renewed", f.am.created)
	}
	if got := f.am.active()[auto.Comment]; !got.EndsAt.Equal(f.now.Add(changeSilenceFor)) {
		t.Errorf("not renewed: ends %v", got.EndsAt)
	}
	// The machine is gone: the run is over, and a new controller ends the silence.
	if err := f.kube.Get(context.Background(), client.ObjectKeyFromObject(leaving), leaving); err != nil {
		t.Fatal(err)
	}
	leaving.Finalizers = nil
	if err := f.kube.Update(context.Background(), leaving); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, f.restart())
	if left := f.am.active(); len(left) != 0 {
		t.Errorf("still silenced: %v", left)
	}
}

func TestASilenceForTheChangeTakesItsAnnotationWithTheRun(t *testing.T) {
	t.Parallel()
	c := monitoredCluster(map[string]string{SilenceAnnotation: SilenceChange})
	leaving := silenceMachine("web-cp-1", "node-1")
	leaving.Finalizers, leaving.DeletionTimestamp = []string{"x"}, &metav1.Time{Time: silenceNow.Add(-time.Minute)}
	f := newSilenceFixture(t, c, leaving)
	f.reconcile(t, f.restart())
	if f.annotation(t, c, SilenceIDAnnotation) == "" || f.annotation(t, c, SilenceAnnotation) != SilenceChange {
		t.Fatal("the silence for the change was not made while the run lasts")
	}
	if err := f.kube.Get(context.Background(), client.ObjectKeyFromObject(leaving), leaving); err != nil {
		t.Fatal(err)
	}
	leaving.Finalizers = nil
	if err := f.kube.Update(context.Background(), leaving); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, f.restart())
	if f.annotation(t, c, SilenceAnnotation) != "" || len(f.am.active()) != 0 {
		t.Errorf("the change silence stays after the run: %v", f.am.active())
	}
	// The next run is not silenced by the last one's annotation.
	again := silenceMachine("web-cp-2", "node-2")
	again.Finalizers, again.DeletionTimestamp = []string{"x"}, &metav1.Time{Time: silenceNow.Add(-time.Minute)}
	if err := f.kube.Create(context.Background(), again); err != nil {
		t.Fatal(err)
	}
	if _, ok := ClusterSilence(c, []clusterv1.Machine{*again}, silenceNow); ok {
		t.Error("the next run is silenced for the whole cluster")
	}
}

func TestSilencesThatAreNotKubehengesAreLeftAlone(t *testing.T) {
	t.Parallel()
	c := monitoredCluster(nil)
	f := newSilenceFixture(t, c)
	f.am.byID = map[string]alertmanagerSilence{
		"theirs": {ID: "theirs", CreatedBy: "ops", Comment: "maintenance", EndsAt: silenceNow.Add(time.Hour)},
		"alike":  {ID: "alike", CreatedBy: "ops", Comment: silenceCommentPrefix + SilenceAnnotation + " on cluster team-a/web", EndsAt: silenceNow.Add(time.Hour)},
	}
	f.reconcile(t, f.restart())
	for id, s := range f.am.byID {
		if s.Status.State == silenceExpired {
			t.Errorf("silence %s of someone else was expired", id)
		}
	}
	if f.am.created != 0 {
		t.Error("a silence was made")
	}
}

func TestTheProxyClientSpeaksAlertmanagersAPI(t *testing.T) {
	t.Parallel()
	const base = "/api/v1/namespaces/" + MonitoringNamespace + "/services/" + AlertmanagerProxyName + "/proxy/api/v2/"
	var posted alertmanagerSilence
	var expired string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base+"silences":
			_, _ = w.Write([]byte(`[{"id":"a","comment":"x","createdBy":"kubehenge","status":{"state":"active"}}]`))
		case r.Method == http.MethodPost && r.URL.Path == base+"silences":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = w.Write([]byte(`{"silenceID":"b"}`))
		case r.Method == http.MethodDelete:
			expired = r.URL.Path
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	am := &proxyAlertmanager{kube: cs}
	ctx := context.Background()
	list, err := am.silences(ctx)
	if err != nil || len(list) != 1 || list[0].Status.State != "active" {
		t.Fatalf("silences %v, %v", list, err)
	}
	id, err := am.set(ctx, &alertmanagerSilence{Comment: "c", Matchers: []silenceMatcher{{Name: "node", Value: "n", IsEqual: true}}})
	if err != nil || id != "b" || posted.Comment != "c" || len(posted.Matchers) != 1 {
		t.Fatalf("set %q %v, posted %+v", id, err, posted)
	}
	if err := am.expire(ctx, "b"); err != nil || expired != base+"silence/b" {
		t.Errorf("expire %v, path %q", err, expired)
	}
}
