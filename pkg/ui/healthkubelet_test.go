package ui

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestAKubeletStillStartingIsNoPodProblem(t *testing.T) {
	t.Parallel()
	now := time.Now()
	pod := func(message string) *corev1.Pod {
		p := &corev1.Pod{Namespace: "kube-system", Name: "kube-proxy-a", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))}
		p.Status.Phase = corev1.PodPending
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  "kube-proxy",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError", Message: message}},
		}}
		return p
	}
	if v, ok := podProblem(pod("services have not yet been read at least once, cannot construct envvars"), now); ok && v.Severity == severityError {
		t.Errorf("a kubelet still starting is an error: %+v", v)
	}
	if v, ok := podProblem(pod(`secret "db" not found`), now); !ok || v.Severity != severityError || v.Reason != "CreateContainerConfigError" {
		t.Errorf("a missing secret is %+v, %v, want a CreateContainerConfigError error", v, ok)
	}
}
