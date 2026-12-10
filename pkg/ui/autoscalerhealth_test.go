package ui

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestHealthSaysWhenTheAutoscalerDoesNotRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	pool := &clusterv1.MachineDeployment{
		Namespace: "default", Name: "one-md-1-x1",
		Labels:      map[string]string{clusterv1.ClusterNameLabel: "one", clusterv1.ClusterTopologyMachineDeploymentNameLabel: "md-1"},
		Annotations: map[string]string{provisioner.AutoscalerMinAnnotation: "0", provisioner.AutoscalerMaxAnnotation: "3"},
	}
	name := provisioner.AutoscalerName(client.ObjectKey{Namespace: "default", Name: "one"})
	labels := map[string]string{provisioner.ClusterNamespaceLabel: "default", provisioner.ClusterNameLabel: "one"}
	deployment := func(available int32) *appsv1.Deployment {
		d := &appsv1.Deployment{Namespace: provisioner.DefaultAutoscalerNamespace, Name: name, Labels: labels}
		d.CreationTimestamp = metav1.NewTime(now.Add(-time.Hour))
		d.Status.AvailableReplicas = available
		return d
	}
	pod := &corev1.Pod{Namespace: provisioner.DefaultAutoscalerNamespace, Name: name + "-abc", Labels: labels}
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
	down := func(t *testing.T, h *harness) string {
		t.Helper()
		b := h.browser()
		b.signIn("viewer@pve")
		v, _ := readHealthView(t, b)
		for _, p := range v.Pools.Items {
			if p.Name == "md-1" {
				return p.AutoscalerDown
			}
		}
		t.Fatalf("no pool md-1: %+v", v.Pools.Items)
		return ""
	}
	t.Run("down", func(t *testing.T) {
		t.Parallel()
		h, _ := healthHarness(t, pool.DeepCopy(), deployment(0), pod.DeepCopy())
		if got := down(t, h); got != "Autoscaler not running: ImagePullBackOff" {
			t.Errorf("autoscalerDown = %q", got)
		}
	})
	t.Run("running", func(t *testing.T) {
		t.Parallel()
		h, _ := healthHarness(t, pool.DeepCopy(), deployment(1))
		if got := down(t, h); got != "" {
			t.Errorf("autoscalerDown = %q, want none", got)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		h, _ := healthHarness(t, pool.DeepCopy(), deployment(0), pod.DeepCopy())
		kube, ok := h.kube.(client.WithWatch)
		if !ok {
			t.Fatal("the harness's client does not watch")
		}
		h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, isDeployment := obj.(*appsv1.Deployment); isDeployment {
					return errors.New("forbidden")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}))
		if got := down(t, h); got != "" {
			t.Errorf("autoscalerDown = %q, want none", got)
		}
	})
}
