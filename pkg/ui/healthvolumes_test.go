package ui

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestHealthVolumeClaimsSayWhy(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var pending, bound corev1.PersistentVolumeClaim
	pending.Namespace, pending.Name, pending.CreationTimestamp = "app", "data", metav1.NewTime(now.Add(-time.Hour))
	pending.Status.Phase = corev1.ClaimPending
	bound.Namespace, bound.Name, bound.CreationTimestamp = "app", "grown", metav1.NewTime(now.Add(-time.Hour))
	bound.Status.Phase = corev1.ClaimBound
	bound.Status.Conditions = []corev1.PersistentVolumeClaimCondition{
		{Type: corev1.PersistentVolumeClaimControllerResizeError, Status: corev1.ConditionTrue, Message: "no room on storage"},
		{Type: corev1.PersistentVolumeClaimNodeResizeError, Status: corev1.ConditionFalse, Message: "healed"},
	}
	var event corev1.Event
	event.Namespace, event.Reason, event.LastTimestamp = "app", "ProvisioningFailed", metav1.NewTime(now)
	event.Message = "failed: rpc error: code = Internal desc = storage full"
	event.InvolvedObject = corev1.ObjectReference{Kind: "PersistentVolumeClaim", Name: "data"}
	wl := &workloadRead{claims: []corev1.PersistentVolumeClaim{pending, bound}, events: []corev1.Event{event}}
	var a attention
	volumesSection(wl, now, &a)
	got := map[string]string{}
	for _, v := range a {
		got[v.What] = v.Message
	}
	if len(a) != 2 || got["Volume claim app/data waiting for a volume"] != "storage full" || got["Volume claim app/grown resize failed"] != "no room on storage" {
		t.Errorf("%+v", a)
	}
}
