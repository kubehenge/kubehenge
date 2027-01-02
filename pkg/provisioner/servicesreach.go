package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	reachName    = "kubehenge-services-reach"
	reachTimeout = 10 * time.Second
)

func (r *Reconciler) reach(ctx context.Context, cluster *clusterv1.Cluster, address string) error {
	if r.Reach != nil {
		return r.Reach(ctx, cluster, address)
	}
	member, found, err := r.Remotes.get(ctx, cluster)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("cluster %s/%s has no kubeconfig yet", cluster.Namespace, cluster.Name)
	}
	return ReachRegistry(ctx, member.config, address)
}

// ReachRegistry asks the registry from the cluster's control plane, through its API server's pod
// proxy, so that no image has to be pulled there first.
func ReachRegistry(ctx context.Context, config *rest.Config, address string) error {
	ctx, cancel := context.WithTimeout(ctx, reachTimeout)
	defer cancel()
	cs, err := kubernetes.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("a client for the cluster: %w", err)
	}
	pods := cs.CoreV1().Pods(metav1.NamespaceSystem)
	// The API server proxies to a Service's pods only, never to another address. So a pod that no
	// scheduler takes, and that never runs, is given the registry's address.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: reachName},
		Spec: corev1.PodSpec{
			SchedulerName:                reachName,
			AutomountServiceAccountToken: new(false),
			Containers:                   []corev1.Container{{Name: reachName, Image: reachName}},
		},
	}
	remove := func(ctx context.Context) {
		ctx, done := context.WithTimeout(context.WithoutCancel(ctx), reachTimeout)
		defer done()
		_ = pods.Delete(ctx, reachName, metav1.DeleteOptions{GracePeriodSeconds: new(int64(0))})
	}
	remove(ctx)
	defer remove(ctx)
	created, err := pods.Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("asking the cluster to reach the registry: %w", err)
	}
	created.Status.PodIP, created.Status.PodIPs = address, []corev1.PodIP{{IP: address}}
	if _, err = pods.UpdateStatus(ctx, created, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("asking the cluster to reach the registry: %w", err)
	}
	answer, err := pods.ProxyGet("https", reachName, strconv.Itoa(RegistryPort), "v2/", nil).DoRaw(ctx)
	if err == nil {
		return nil
	}
	// The API server's own words say why it could not, such as a refused or timed out connection.
	var said metav1.Status
	if json.Unmarshal(answer, &said) == nil && said.Message != "" {
		return fmt.Errorf("the cluster cannot reach the registry at %s: %s: %w", address, said.Message, err)
	}
	return fmt.Errorf("the cluster cannot reach the registry at %s: %w", address, err)
}
