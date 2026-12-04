package ui

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestAPreemptedPodItsControllerReplacesIsNoNews(t *testing.T) {
	t.Parallel()
	owner := []metav1.OwnerReference{{Kind: "Job", Name: "helm-install", Controller: new(true)}}
	notController := []metav1.OwnerReference{{Kind: "Job", Name: "helm-install"}}
	for _, c := range []struct {
		name     string
		reason   string
		owners   []metav1.OwnerReference
		deleting bool
		listed   bool
	}{
		{"preempted with a controller", "Preempting", owner, false, false},
		{"preempted without an owner", "Preempting", nil, false, true},
		{"preempted with an owner that is no controller", "Preempting", notController, false, true},
		{"rejected at admission with a controller", "UnexpectedAdmissionError", owner, false, false},
		{"rejected at admission without an owner", "UnexpectedAdmissionError", nil, false, true},
		{"evicted with a controller", "Evicted", owner, false, true},
		{"failed while deleted with a controller", "", owner, true, false},
		{"failed while deleted without an owner", "", nil, true, true},
		{"failed with a controller", "", owner, false, true},
	} {
		p := &corev1.Pod{
			Namespace: "kube-system", Name: "helm-install-x", OwnerReferences: c.owners,
			Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: c.reason},
		}
		if c.deleting {
			p.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		}
		if _, listed := podProblem(p, time.Now()); listed != c.listed {
			t.Errorf("%s: listed = %v, want %v", c.name, listed, c.listed)
		}
	}
}
