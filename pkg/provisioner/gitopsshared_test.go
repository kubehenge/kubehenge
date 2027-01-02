package provisioner

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	sharedChoice = `{"enabled":true,"engine":"shared","auth":"none","repository":{"url":"https://git.example.org/a/b.git","revision":"main","path":"clusters/web"}}`
	offeringMark = `{"registry":{"enabled":false},"gitops":true}`
	sharedEntry  = "team-a.web"
)

type sharedRig struct {
	t                *testing.T
	r                *Reconciler
	kube             client.Client
	holder, web      *clusterv1.Cluster
	services, client *gitOpsWorkload
}

func newSharedRig(t *testing.T) *sharedRig {
	t.Helper()
	holder := withAddons(servicesCluster("services", "10.0.0.20", offeringMark, 1), map[string]string{gitopsVariable: sharedHolderGitOps})
	web := withAddons(storageCluster(), map[string]string{gitopsVariable: sharedChoice})
	web.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "10.0.0.30", Port: 6443}
	r, kube := newReconciler(t, &fakeCloud{}, holder, web)
	rig := &sharedRig{t: t, r: r, kube: kube, holder: holder, web: web, services: newGitOpsWorkload(t), client: newGitOpsWorkload(t)}
	rig.services.install()
	rig.client.install()
	r.Remotes = &Remotes{Reader: kube, byCluster: map[string]remote{}}
	rig.reach(holder, rig.services)
	rig.reach(web, rig.client)
	return rig
}

const sharedHolderGitOps = `{"enabled":true,"engine":"argocd","auth":"none","repository":{"url":"https://git.example.org/a/hub.git","revision":"main","path":"."}}`

func (s *sharedRig) reach(c *clusterv1.Cluster, w *gitOpsWorkload) {
	s.r.Remotes.byCluster[remoteKey(c)] = remote{client: w, until: time.Now().Add(time.Hour)}
}

func (s *sharedRig) run() *clusterv1.Cluster {
	s.t.Helper()
	if _, err := s.r.Reconcile(s.t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(s.web)}); err != nil {
		s.t.Fatal(err)
	}
	got := &clusterv1.Cluster{}
	if err := s.kube.Get(s.t.Context(), client.ObjectKeyFromObject(s.web), got); err != nil {
		s.t.Fatal(err)
	}
	return got
}

func (s *sharedRig) entry(kind, name string) *unstructured.Unstructured {
	return s.services.object(kind, argoCDNamespace, name)
}

func (s *sharedRig) token() string {
	s.t.Helper()
	var config struct {
		BearerToken string `json:"bearerToken"`
	}
	if err := json.Unmarshal(secretData(s.t, s.entry(secretKind, sharedEntry+"-cluster"))["config"], &config); err != nil {
		s.t.Fatal(err)
	}
	return config.BearerToken
}

func TestTheSharedArgoCDDeploysToThatClusterOnly(t *testing.T) {
	t.Parallel()
	s := newSharedRig(t)
	got := s.run()
	if !meta.IsStatusConditionTrue(got.Status.Conditions, SharedArgoCDCondition) {
		t.Fatalf("not connected: %+v", got.Status.Conditions)
	}
	project := s.entry(appProjectGVK.Kind, sharedEntry)
	destinations, _, err := unstructured.NestedSlice(project.Object, "spec", "destinations")
	if err != nil || len(destinations) != 1 || !strings.Contains(toJSON(t, destinations), "https://10.0.0.30:6443") {
		t.Errorf("destinations: %v %v", destinations, err)
	}
	app := s.entry(applicationGVK.Kind, sharedEntry)
	if name, _, _ := unstructured.NestedString(app.Object, "spec", "project"); name != sharedEntry {
		t.Errorf("project %q", name)
	}
	if got := string(secretData(t, s.entry(secretKind, sharedEntry+"-repo"))["project"]); got != sharedEntry {
		t.Errorf("repository kept for %q", got)
	}
	if s.client.object("ClusterRoleBinding", "", sharedAccount) == nil {
		t.Error("no account in the cluster")
	}
}

func TestTheSharedTokenIsRenewedAfterALongStopAndEntriesReturn(t *testing.T) {
	t.Parallel()
	s := newSharedRig(t)
	now := time.Now()
	s.r.Now = func() time.Time { return now }
	s.run()
	s.run()
	if got := s.token(); got != "token-1" {
		t.Fatalf("token %q", got)
	}
	now = now.Add(40 * 24 * time.Hour)
	s.run()
	if got := s.token(); got != "token-2" {
		t.Errorf("after a long stop: token %q", got)
	}
	s.services = newGitOpsWorkload(t)
	s.services.install()
	s.reach(s.holder, s.services)
	s.run()
	if s.entry(applicationGVK.Kind, sharedEntry) == nil || s.token() != "token-3" {
		t.Error("the new services cluster did not get the cluster's entries")
	}
}

func TestLeavingTheSharedArgoCDKeepsWhatWasDeployed(t *testing.T) {
	t.Parallel()
	s := newSharedRig(t)
	s.run()
	app := s.entry(applicationGVK.Kind, sharedEntry)
	app.SetFinalizers([]string{"resources-finalizer.argocd.argoproj.io"})
	s.services.put(app)
	current := s.run()
	for i := range current.Spec.Topology.Variables {
		if current.Spec.Topology.Variables[i].Name == gitopsVariable {
			current.Spec.Topology.Variables[i].Value.Raw = []byte(`{"enabled":false}`)
		}
	}
	if err := s.kube.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	got := s.run()
	for kind, name := range map[string]string{applicationGVK.Kind: sharedEntry, appProjectGVK.Kind: sharedEntry, secretKind: sharedEntry + "-cluster"} {
		if s.entry(kind, name) != nil {
			t.Errorf("%s %s is still there", kind, name)
		}
	}
	if s.client.object("ServiceAccount", sharedAccountNamespace, sharedAccount) != nil {
		t.Error("the account is still there")
	}
	if meta.FindStatusCondition(got.Status.Conditions, SharedArgoCDCondition) != nil {
		t.Error("still marked")
	}
}

func TestTheSharedArgoCDWaitsForItsServicesCluster(t *testing.T) {
	t.Parallel()
	s := newSharedRig(t)
	delete(s.r.Remotes.byCluster, remoteKey(s.holder))
	cond := meta.FindStatusCondition(s.run().Status.Conditions, SharedArgoCDCondition)
	if cond == nil || cond.Reason != "Waiting" {
		t.Fatalf("condition %+v", cond)
	}
}

func TestTheSharedArgoCDForgetsClustersThatAreGone(t *testing.T) {
	t.Parallel()
	s := newSharedRig(t)
	s.run()
	other := s.entry(applicationGVK.Kind, sharedEntry)
	other.SetName("team-b.web")
	other.SetLabels(map[string]string{sharedLabel: "team-b.web"})
	s.services.put(other)
	s.r.sweepShared(t.Context(), s.holder)
	if s.entry(applicationGVK.Kind, "team-b.web") != nil || s.entry(applicationGVK.Kind, sharedEntry) == nil {
		t.Error("swept the wrong entries")
	}
}

func TestAClusterWithItsOwnApplicationsKeepsItsArgoCD(t *testing.T) {
	t.Parallel()
	w := newGitOpsWorkload(t)
	w.install()
	bootstrap := &unstructured.Unstructured{}
	bootstrap.SetGroupVersionKind(applicationGVK)
	bootstrap.SetNamespace(argoCDNamespace)
	bootstrap.SetName(bootstrapApplication)
	w.put(bootstrap)
	if own, err := hasOwnApplications(t.Context(), w); err != nil || own {
		t.Fatalf("Kubehenge's own counts: %v %v", own, err)
	}
	mine := bootstrap.DeepCopy()
	mine.SetName("mine")
	w.put(mine)
	if own, err := hasOwnApplications(t.Context(), w); err != nil || !own {
		t.Fatalf("missed an Application: %v %v", own, err)
	}
}

func TestWhatTheSharedArgoCDRefuses(t *testing.T) {
	t.Parallel()
	holder := withAddons(servicesCluster("services", "10.0.0.20", offeringMark, 1), map[string]string{gitopsVariable: sharedChoice})
	if len(validateSharedArgoCD(holder)) != 1 {
		t.Error("the services cluster may choose the shared Argo CD")
	}
	off := servicesCluster("services", "10.0.0.20", offeringMark, 1)
	if len(validateSharedArgoCD(off)) != 1 {
		t.Error("it may offer an Argo CD it does not run")
	}
	own := withAddons(storageCluster(), map[string]string{gitopsVariable: sharedHolderGitOps})
	meta.SetStatusCondition(&own.Status.Conditions, trueCondition(OwnApplicationsCondition))
	moved := withAddons(storageCluster(), map[string]string{gitopsVariable: sharedChoice})
	if len(validateLeavingOwnArgoCD(own, moved)) != 1 {
		t.Error("a cluster with its own Applications may move")
	}
	if len(validateLeavingOwnArgoCD(nil, moved)) != 0 {
		t.Error("a new cluster is refused")
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func trueCondition(kind string) metav1.Condition {
	return metav1.Condition{Type: kind, Status: metav1.ConditionTrue, Reason: "Test"}
}
