package provisioner

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const healNamespace = "kubehenge-system"

func healCluster(name string) *clusterv1.Cluster {
	c := settledCluster(name, "v1.36.5+rke2r1", nil)
	c.Spec.Topology.ClassRef.Name = "kubehenge-rke2"
	return c
}

func healKube(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clusterv1.AddToScheme, corev1.AddToScheme, batchv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithStatusSubresource(&clusterv1.Cluster{}).Build()
}

func healVersions(kube client.Client, now time.Time) *TemplateVersions {
	return &TemplateVersions{Client: kube, Reader: kube, ClassNamespace: healNamespace, Now: func() time.Time { return now }}
}

func healRequests() *corev1.ConfigMap {
	return &corev1.ConfigMap{Namespace: healNamespace, Name: TemplateRequestsName}
}

func healJob(name string, created time.Time, state batchv1.JobConditionType) *batchv1.Job {
	j := &batchv1.Job{Namespace: healNamespace, Name: name, Labels: map[string]string{TemplateRefreshLabel: "true"}, CreationTimestamp: metav1.NewTime(created)}
	if state != "" {
		j.Status.Conditions = []batchv1.JobCondition{{Type: state, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(created.Add(10 * time.Minute))}}
	}
	return j
}

func healState(t *testing.T, kube client.Client, name string) *metav1.Condition {
	t.Helper()
	c := &clusterv1.Cluster{}
	if err := kube.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: name}, c); err != nil {
		t.Fatal(err)
	}
	return meta.FindStatusCondition(c.Status.Conditions, TemplateMissingCondition)
}

func healAsked(t *testing.T, kube client.Client) map[string]string {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(healRequests()), cm); err != nil {
		t.Fatal(err)
	}
	return cm.Data
}

const healKey = "rke2-almalinux-10"

func TestHealMissingAsksOnceForALineTwoClustersNeed(t *testing.T) {
	t.Parallel()
	kube := healKube(t, healCluster("a"), healCluster("b"), healRequests())
	p := healVersions(kube, day(20))
	for range 2 {
		if err := p.healMissing(context.Background(), &poolTemplates{builds: NodeImageBuilds{}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := healAsked(t, kube); len(got) != 1 || !strings.Contains(got[healKey], healRequestBy) {
		t.Fatalf("requests %v", got)
	}
	for _, name := range []string{"a", "b"} {
		cond := healState(t, kube, name)
		if cond == nil || cond.Reason != HealWaiting || !strings.Contains(cond.Message, "Machine changes wait for template "+healKey) {
			t.Errorf("%s: %+v", name, cond)
		}
	}
	// The request is the missing line's own, which the Job builds only if it still has no build.
	if _, err := ParseRequestLine(healKey); err != nil {
		t.Error(err)
	}
}

func TestHealMissingNeverAsksForALineWithABuild(t *testing.T) {
	t.Parallel()
	c := healCluster("a")
	line, err := ClusterLines(c)
	if err != nil {
		t.Fatal(err)
	}
	// The cluster had the condition from before the line was rebuilt.
	c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{Type: TemplateMissingCondition, Status: metav1.ConditionTrue, Reason: HealFailed})
	kube := healKube(t, c, healRequests())
	seen := &poolTemplates{builds: NodeImageBuilds{templates.LineKey(line[0]): {day(1)}}}
	if err := healVersions(kube, day(20)).healMissing(context.Background(), seen); err != nil {
		t.Fatal(err)
	}
	if got := healAsked(t, kube); len(got) != 0 {
		t.Errorf("requests %v", got)
	}
	if cond := healState(t, kube, "a"); cond != nil {
		t.Errorf("condition stays: %+v", cond)
	}
}

func TestHealMissingStatesFollowTheJobs(t *testing.T) {
	t.Parallel()
	now := day(20)
	for name, tc := range map[string]struct {
		objects  []client.Object
		reason   string
		asks     bool
		contains string
	}{
		"a build under way":     {[]client.Object{healJob("j", now.Add(-time.Hour), "")}, HealBuilding, false, "Building now"},
		"a request not started": {[]client.Object{}, HealWaiting, true, "starts soon"},
		"a failure just now": {
			[]client.Object{healJob("j", now.Add(-20*time.Minute), batchv1.JobFailed)}, HealFailed, false, "Retries at",
		},
		"a failure long ago": {
			[]client.Object{healJob("j", now.Add(-5*time.Hour), batchv1.JobFailed)}, HealWaiting, true, "",
		},
		"a success": {
			[]client.Object{healJob("j", now.Add(-time.Hour), batchv1.JobComplete)}, HealWaiting, true, "",
		},
		"two failures double the wait": {
			[]client.Object{healJob("j1", now.Add(-3*time.Hour), batchv1.JobFailed), healJob("j2", now.Add(-20*time.Minute), batchv1.JobFailed)},
			HealFailed, false, "Retries at",
		},
	} {
		objects := append([]client.Object{healCluster("a"), healRequests(), &corev1.ConfigMap{
			Namespace: healNamespace, Name: TemplateRefreshName,
			Data: map[string]string{RefreshState: "failed", RefreshError: "template build: no mirror. Check the network"},
		}}, tc.objects...)
		kube := healKube(t, objects...)
		if err := healVersions(kube, now).healMissing(context.Background(), &poolTemplates{builds: NodeImageBuilds{}}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cond := healState(t, kube, "a")
		if cond == nil || cond.Reason != tc.reason || !strings.Contains(cond.Message, tc.contains) {
			t.Errorf("%s: %+v", name, cond)
			continue
		}
		if tc.reason == HealFailed && !strings.Contains(cond.Message, "no mirror") {
			t.Errorf("%s: the reason is missing: %s", name, cond.Message)
		}
		if asked := len(healAsked(t, kube)) > 0; asked != tc.asks {
			t.Errorf("%s: asked %v", name, asked)
		}
	}
}

func TestHealMissingARestartNeitherAsksTwiceNorForgets(t *testing.T) {
	t.Parallel()
	kube := healKube(t, healCluster("a"), healRequests())
	seen := &poolTemplates{builds: NodeImageBuilds{}}
	if err := healVersions(kube, day(20)).healMissing(context.Background(), seen); err != nil {
		t.Fatal(err)
	}
	// A new controller, with nothing in memory, finds the request and adds none.
	if err := healVersions(kube, day(20).Add(time.Minute)).healMissing(context.Background(), seen); err != nil {
		t.Fatal(err)
	}
	if got := healAsked(t, kube); len(got) != 1 {
		t.Errorf("requests %v", got)
	}
	// The request is taken and its Job runs: one more pass asks for nothing and says building.
	cm := healRequests()
	cm.Data = nil
	if err := kube.Update(context.Background(), cm); err != nil {
		t.Fatal(err)
	}
	if err := kube.Create(context.Background(), healJob("j", day(20), "")); err != nil {
		t.Fatal(err)
	}
	if err := healVersions(kube, day(20).Add(2*time.Minute)).healMissing(context.Background(), seen); err != nil {
		t.Fatal(err)
	}
	if cond := healState(t, kube, "a"); cond == nil || cond.Reason != HealBuilding || len(healAsked(t, kube)) != 0 {
		t.Errorf("%+v %v", cond, healAsked(t, kube))
	}
}

func TestHealMissingWithTheRefreshOffNamesTheCommand(t *testing.T) {
	t.Parallel()
	c := healCluster("a")
	c.Spec.Topology.ClassRef.Name = "kubehenge-kubeadm"
	c.Spec.Topology.Version = "v1.36.5"
	kube := healKube(t, c)
	p := healVersions(kube, day(20))
	if err := p.healMissing(context.Background(), &poolTemplates{builds: NodeImageBuilds{}}); err != nil {
		t.Fatal(err)
	}
	cond := healState(t, kube, "a")
	const want = "The template refresh is off. Build it with: kubehenge template refresh --missing kubeadm-v1.36.5-almalinux-10 --missing-only --node <node>"
	if cond == nil || cond.Reason != HealOff || !strings.Contains(cond.Message, want) {
		t.Fatalf("%+v", cond)
	}
	lines, err := ClusterLines(c)
	if err != nil {
		t.Fatal(err)
	}
	built := NodeImageBuilds{templates.LineKey(lines[0]): {day(1)}}
	if err := p.healMissing(context.Background(), &poolTemplates{builds: built}); err != nil {
		t.Fatal(err)
	}
	if cond := healState(t, kube, "a"); cond != nil {
		t.Errorf("kept %+v", cond)
	}
}

func TestHealMissingLeavesTalosAndAnOffRefreshAlone(t *testing.T) {
	t.Parallel()
	talos := healCluster("t")
	talos.Spec.Topology.ClassRef.Name = "kubehenge-talos"
	kube := healKube(t, talos, healRequests())
	if err := healVersions(kube, day(20)).healMissing(context.Background(), &poolTemplates{builds: NodeImageBuilds{}}); err != nil {
		t.Fatal(err)
	}
	if got := healAsked(t, kube); len(got) != 0 {
		t.Errorf("requests %v", got)
	}
	off := &TemplateVersions{Client: kube, ClassNamespace: healNamespace}
	if err := off.healMissing(context.Background(), &poolTemplates{}); err != nil {
		t.Fatal(err)
	}
}
