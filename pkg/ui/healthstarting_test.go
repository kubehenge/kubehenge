package ui

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func startingPod(age time.Duration, now time.Time, phase corev1.PodPhase, ready corev1.ConditionStatus) *corev1.Pod {
	p := &corev1.Pod{
		Namespace: "monitoring", Name: "grafana", CreationTimestamp: metav1.Time{Time: now.Add(-age)},
		Status: corev1.PodStatus{Phase: phase},
	}
	if phase == corev1.PodRunning {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: ready, LastTransitionTime: metav1.Time{Time: now.Add(-age)}}}
	}
	return p
}

func TestAPodStillStartingIsProgress(t *testing.T) {
	t.Parallel()
	now := time.Now()
	job := []metav1.OwnerReference{{Kind: "Job", Name: "install", Controller: new(true)}}
	for _, c := range []struct {
		name   string
		pod    *corev1.Pod
		listed bool
	}{
		{"running, not ready, a minute old", startingPod(time.Minute, now, corev1.PodRunning, corev1.ConditionFalse), true},
		{"running, not ready, four minutes old", startingPod(4*time.Minute, now, corev1.PodRunning, corev1.ConditionFalse), true},
		{"pending, a minute old", startingPod(time.Minute, now, corev1.PodPending, corev1.ConditionFalse), true},
		{"ready", startingPod(time.Minute, now, corev1.PodRunning, corev1.ConditionTrue), false},
		{"succeeded", startingPod(time.Minute, now, corev1.PodSucceeded, corev1.ConditionFalse), false},
	} {
		v, listed := podProblem(c.pod, now)
		if listed != c.listed || (listed && (v.Severity != severityProgress || v.Reason != "Starting")) {
			t.Errorf("%s: listed = %v (%s, %s), want %v", c.name, listed, v.Severity, v.Reason, c.listed)
		}
	}
	jobPod := startingPod(time.Minute, now, corev1.PodPending, corev1.ConditionFalse)
	jobPod.OwnerReferences = job
	if _, listed := podProblem(jobPod, now); listed {
		t.Error("a Job's pod is listed")
	}
	gone := startingPod(time.Minute, now, corev1.PodRunning, corev1.ConditionFalse)
	gone.DeletionTimestamp = &metav1.Time{Time: now}
	if _, listed := podProblem(gone, now); listed {
		t.Error("a pod being deleted is listed")
	}
}

func TestAFailingPodIsListedWithItsNode(t *testing.T) {
	t.Parallel()
	now := time.Now()
	pod := startingPod(6*time.Minute, now, corev1.PodPending, corev1.ConditionFalse)
	pod.Spec.NodeName = "demo-md-0-abc"
	var a attention
	podsSection(&workloadRead{pods: []corev1.Pod{*pod}}, now, &a)
	if len(a) != 1 || a[0].Pod.Node != "demo-md-0-abc" {
		t.Errorf("needing attention %+v", a)
	}
}

func TestAPodPastItsStartupGraceIsJudgedAsBefore(t *testing.T) {
	t.Parallel()
	now := time.Now()
	v, listed := podProblem(startingPod(6*time.Minute, now, corev1.PodPending, corev1.ConditionFalse), now)
	if !listed || v.Severity != severityWarning || v.Reason != "Pending" {
		t.Errorf("pending: %v %s %s", listed, v.Severity, v.Reason)
	}
	v, listed = podProblem(startingPod(6*time.Minute, now, corev1.PodRunning, corev1.ConditionFalse), now)
	if !listed || v.Severity != severityWarning || v.Reason != "NotReady" {
		t.Errorf("not ready: %v %s %s", listed, v.Severity, v.Reason)
	}
}

func TestAStartingPodMakesTheVerdictChanging(t *testing.T) {
	t.Parallel()
	now := time.Now()
	wl := &workloadRead{pods: []corev1.Pod{*startingPod(time.Minute, now, corev1.PodRunning, corev1.ConditionFalse)}}
	var a attention
	podsSection(wl, now, &a)
	if len(a) != 1 || a[0].What != "Pod monitoring/grafana starting" || a[0].Severity != severityProgress {
		t.Fatalf("attention = %+v", a)
	}
	if got := verdict(&clusterv1.Cluster{}, false, a); got != verdictChanging {
		t.Errorf("verdict = %s, want %s", got, verdictChanging)
	}
}
