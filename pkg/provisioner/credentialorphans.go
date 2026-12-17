package provisioner

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type CredentialOrphans struct {
	Client   client.Client
	Interval time.Duration
	Grace    time.Duration
	Now      func() time.Time
}

func (*CredentialOrphans) NeedLeaderElection() bool { return true }

func (o *CredentialOrphans) Start(ctx context.Context) error {
	tick := time.NewTicker(o.Interval)
	defer tick.Stop()
	for {
		run, cancel := context.WithTimeout(ctx, o.Interval)
		err := o.RunOnce(run)
		cancel()
		if err != nil && ctx.Err() == nil {
			ctrl.LoggerFrom(ctx).WithName("credential-orphans").Error(err, "looking after the credentials stored ahead of their clusters")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (o *CredentialOrphans) RunOnce(ctx context.Context) error {
	secrets := &corev1.SecretList{}
	if err := o.Client.List(ctx, secrets, client.HasLabels{CredentialClusterLabel, CreateRequestKey}); err != nil {
		return fmt.Errorf("listing the clusters' credentials: %w", err)
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	for i := range secrets.Items {
		s := &secrets.Items[i]
		if s.Type != CredentialType || len(s.OwnerReferences) > 0 {
			continue
		}
		cluster := &clusterv1.Cluster{}
		err := o.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: s.Labels[CredentialClusterLabel]}, cluster)
		switch {
		case err == nil:
			s.OwnerReferences = []metav1.OwnerReference{CredentialOwner(cluster)}
			delete(s.Labels, CreateRequestKey)
			if err = o.Client.Update(ctx, s); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
				return fmt.Errorf("making cluster %s the owner of %s: %w", cluster.Name, s.Name, err)
			}
		case apierrors.IsNotFound(err):
			if now().Sub(s.CreationTimestamp.Time) < o.Grace {
				continue
			}
			// The resource version keeps the delete off a key a later create stored in its place.
			if err = o.Client.Delete(ctx, s, client.Preconditions{UID: &s.UID, ResourceVersion: &s.ResourceVersion}); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
				return fmt.Errorf("deleting %s, whose cluster never came: %w", s.Name, err)
			}
		default:
			return fmt.Errorf("reading cluster %s: %w", s.Labels[CredentialClusterLabel], err)
		}
	}
	return nil
}

func CredentialOwner(c *clusterv1.Cluster) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: clusterv1.GroupVersion.String(), Kind: clusterSpecKind, Name: c.Name, UID: c.UID}
}
