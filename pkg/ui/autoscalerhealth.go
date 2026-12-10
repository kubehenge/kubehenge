package ui

import (
	"context"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// autoscalerGrace is how long an autoscaler may be down before the page says so: a rollout or a
// restart passes within it.
const autoscalerGrace = 5 * time.Minute

const autoscalerDownText = "Autoscaler not running"

// hasAutoscaledPool tells whether any pool of the read is sized by the autoscaler.
func (m *managementRead) hasAutoscaledPool() bool {
	for i := range m.deployments {
		if autoscalingOf(m.deployments[i].Annotations) != nil {
			return true
		}
	}
	return false
}

// autoscalerDown says, for a cluster with an autoscaled pool, that its autoscaler does not run and
// why, or gives "" while it runs, has not been down long, or cannot be read.
func autoscalerDown(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, wl *workloadRead, now time.Time) string {
	read := autoscalerInManagement
	if placedInside(c) {
		read = func(_ context.Context, _ client.Reader, c *clusterv1.Cluster, wl *workloadRead) ([]corev1.Pod, time.Time, bool) {
			return autoscalerInside(c, wl)
		}
	}
	pods, since, down := read(ctx, kube, c, wl)
	if !down || now.Sub(since) < autoscalerGrace {
		return ""
	}
	for i := range pods {
		if why := podWhyNotRunning(&pods[i]); why != "" {
			return autoscalerDownText + ": " + why
		}
	}
	return autoscalerDownText
}

// autoscalerInside reads the autoscaler that runs in the cluster from the pods already read. It
// reads nothing new when those could not be read in full.
func autoscalerInside(c *clusterv1.Cluster, wl *workloadRead) ([]corev1.Pod, time.Time, bool) {
	if wl.skipped != "" || wl.connectErr != nil || wl.podsErr != nil || wl.podsTruncated {
		return nil, time.Time{}, false
	}
	var pods []corev1.Pod
	since := c.CreationTimestamp.Time
	for i := range wl.pods {
		if p := &wl.pods[i]; provisioner.WorkloadAutoscalerPod(p) {
			if podReady(p) {
				return nil, time.Time{}, false
			}
			pods = append(pods, *p)
			since = p.CreationTimestamp.Time
		}
	}
	return pods, since, true
}

// autoscalerInManagement reads the autoscaler's Deployment, and its pods while it has none available.
func autoscalerInManagement(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, _ *workloadRead) ([]corev1.Pod, time.Time, bool) {
	key := client.ObjectKeyFromObject(c)
	ns := provisioner.DefaultAutoscalerNamespace
	var d appsv1.Deployment
	err := kube.Get(ctx, client.ObjectKey{Namespace: ns, Name: provisioner.AutoscalerName(key)}, &d)
	switch {
	case apierrors.IsNotFound(err):
		return nil, c.CreationTimestamp.Time, true
	case err != nil || d.Status.AvailableReplicas > 0:
		return nil, time.Time{}, false
	}
	since := d.CreationTimestamp.Time
	if a := findDeploymentCondition(&d, appsv1.DeploymentAvailable); a != nil {
		since = a.LastTransitionTime.Time
	}
	var list corev1.PodList
	err = kube.List(ctx, &list, client.InNamespace(ns), client.MatchingLabels{
		provisioner.ClusterNamespaceLabel: key.Namespace, provisioner.ClusterNameLabel: key.Name,
	})
	if err != nil {
		return nil, since, true
	}
	return list.Items, since, true
}

func placedInside(c *clusterv1.Cluster) bool {
	for _, v := range c.Spec.Topology.Variables {
		if v.Name == autoscalerVariable {
			return placesAutoscalerInside(v.Value.Raw)
		}
	}
	return false
}

func findDeploymentCondition(d *appsv1.Deployment, t appsv1.DeploymentConditionType) *appsv1.DeploymentCondition {
	for i := range d.Status.Conditions {
		if d.Status.Conditions[i].Type == t {
			return &d.Status.Conditions[i]
		}
	}
	return nil
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// podWhyNotRunning is the reason a container waits or ended with, else the scheduler's.
func podWhyNotRunning(p *corev1.Pod) string {
	for i := range p.Status.ContainerStatuses {
		cs := &p.Status.ContainerStatuses[i]
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" {
			return w.Reason
		}
		if t := cs.State.Terminated; t != nil && t.Reason != "" {
			return t.Reason
		}
		if t := cs.LastTerminationState.Terminated; t != nil && t.Reason != "" {
			return t.Reason
		}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason != "" {
			return c.Reason
		}
	}
	return ""
}
