package provisioner

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	reachName     = "kubehenge-services-reach"
	reachPortName = "https"
	reachTimeout  = 10 * time.Second
)

func (r *Reconciler) reach(ctx context.Context, cluster *clusterv1.Cluster, address string) error {
	if r.Reach != nil {
		return r.Reach(ctx, cluster, address)
	}
	remote, found, err := r.Remotes.get(ctx, cluster)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("cluster %s/%s has no kubeconfig yet", cluster.Namespace, cluster.Name)
	}
	return ReachRegistry(ctx, remote.config, address)
}

// ReachRegistry asks the registry from the cluster's control plane, through its API server's service
// proxy, so that no image has to be pulled there first.
func ReachRegistry(ctx context.Context, config *rest.Config, address string) error {
	ctx, cancel := context.WithTimeout(ctx, reachTimeout)
	defer cancel()
	cs, err := kubernetes.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("a client for the cluster: %w", err)
	}
	meta := metav1.ObjectMeta{Name: reachName, Namespace: metav1.NamespaceSystem}
	// The API server's service proxy resolves Endpoints, not EndpointSlices.
	endpoints := &corev1.Endpoints{ObjectMeta: meta, Subsets: []corev1.EndpointSubset{{ //nolint:staticcheck // see the line above
		Addresses: []corev1.EndpointAddress{{IP: address}},
		Ports:     []corev1.EndpointPort{{Name: reachPortName, Port: RegistryPort}},
	}}}
	service := &corev1.Service{ObjectMeta: meta, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: reachPortName, Port: RegistryPort}}}}
	core := cs.CoreV1()
	defer func() {
		after, done := context.WithTimeout(context.WithoutCancel(ctx), reachTimeout)
		defer done()
		_ = core.Services(meta.Namespace).Delete(after, reachName, metav1.DeleteOptions{})
		_ = core.Endpoints(meta.Namespace).Delete(after, reachName, metav1.DeleteOptions{})
	}()
	if _, err = core.Endpoints(meta.Namespace).Create(ctx, endpoints, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
		_, err = core.Endpoints(meta.Namespace).Update(ctx, endpoints, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("asking the cluster to reach the registry: %w", err)
	}
	if _, err = core.Services(meta.Namespace).Create(ctx, service, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("asking the cluster to reach the registry: %w", err)
	}
	// The API server answers "unavailable" until it has seen the Endpoints.
	var answer error
	_ = wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		_, answer = core.Services(meta.Namespace).ProxyGet(reachPortName, reachName, reachPortName, "v2/", nil).DoRaw(ctx)
		return !apierrors.IsServiceUnavailable(answer), nil
	})
	if err = answer; err != nil {
		return fmt.Errorf("the cluster cannot reach the registry at %s: %w", address, err)
	}
	return nil
}
