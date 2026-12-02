package ui

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestAPreemptedPodItsControllerReplacesIsNoNews(t *testing.T) {
	owner := []metav1.OwnerReference{{Kind: "Job", Name: "helm-install", Controller: ptr.To(true)}}
	notController := []metav1.OwnerReference{{Kind: "Job", Name: "helm-install"}}
	for _, c := range []struct {
		name   string
		reason string
		owners []metav1.OwnerReference
		listed bool
	}{
		{"preempted with a controller", "Preempting", owner, false},
		{"preempted without an owner", "Preempting", nil, true},
		{"preempted with an owner that is no controller", "Preempting", notController, true},
		{"evicted with a controller", "Evicted", owner, true},
	} {
		p := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "helm-install-x", OwnerReferences: c.owners},
			Status:     corev1.PodStatus{Phase: corev1.PodFailed, Reason: c.reason},
		}
		if _, listed := podProblem(p, time.Now()); listed != c.listed {
			t.Errorf("%s: listed = %v, want %v", c.name, listed, c.listed)
		}
	}
}
