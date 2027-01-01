package provisioner

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	locationAnnotation = "kubehenge.dev/location"
	localLocation      = "local"
)

func locationOf(c *clusterv1.Cluster) string {
	if name := c.Annotations[locationAnnotation]; name != "" {
		return name
	}
	return localLocation
}

func (r *Reconciler) ensureLocationSecret(ctx context.Context, cluster *clusterv1.Cluster) error {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: cluster.Name + ".capmox"},
		StringData: map[string]string{
			"url":      "http://127.0.0.1:8006/location/" + locationOf(cluster),
			"token":    "relay@pve!unused",
			"secret":   "unused",
			"insecure": "false",
		},
	}
	if err := r.Client.Create(ctx, s); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("writing the cluster's Proxmox VE reference: %w", err)
	}
	return nil
}
