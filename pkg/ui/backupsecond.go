package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func readSchedule(ctx context.Context, v dynamic.Interface, name string) (*unstructured.Unstructured, error) {
	schedule, err := v.Resource(veleroSchedule).Namespace(provisioner.VeleroNamespace).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil //nolint:nilnil // no schedule yet
	case err != nil:
		return nil, fmt.Errorf("reading the schedule: %w", err)
	}
	return schedule, nil
}

func nameTargets(b *provisioner.Backups, backups []backupView) {
	if b.SecondTarget == "" {
		return
	}
	for i := range backups {
		switch v := &backups[i]; {
		case v.From != "":
		case provisioner.SecondBackupLocation(v.location):
			v.Target = b.SecondTarget
		default:
			v.Target = b.Target
		}
	}
}

func targetsAttention(b *provisioner.Backups, first, second *unstructured.Unstructured, backups []backupView, now time.Time) []attentionView {
	out := backupsAttention(first, backups, now)
	if b.SecondTarget == "" {
		return out
	}
	theirs := slices.DeleteFunc(slices.Clone(backups), func(v backupView) bool { return !provisioner.SecondBackupLocation(v.location) })
	for i := range theirs {
		theirs[i].location = ""
	}
	return append(namedAttention(out, b.Target), namedAttention(backupsAttention(second, theirs, now), b.SecondTarget)...)
}

func namedAttention(found []attentionView, target string) []attentionView {
	named := strings.NewReplacer("Last backup", "Last backup to "+target, "Backups overdue", "Backups to "+target+" overdue")
	for i := range found {
		found[i].What = named.Replace(found[i].What)
	}
	return found
}

func (s *Server) noteMissingSecondKey(ctx context.Context, kube client.Client, c *clusterv1.Cluster, view *backupsView) error {
	b := backupsOf(c)
	if b.SecondTarget == "" || b.SecondTarget == provisioner.ServicesTargetName {
		return nil
	}
	namespace, name, why := c.Namespace, provisioner.SecondBackupCredentialName(c.Name), "No access key. Store one in Options."
	if b.SharedCredential {
		namespace, name, why = s.Namespace, provisioner.TargetKeySecretName(b.SecondTarget), "The target has no key. Set one in Administration."
	}
	err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &corev1.Secret{})
	if apierrors.IsNotFound(err) && !b.SharedCredential && b.Target == provisioner.ServicesTargetName {
		err = kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: provisioner.ClusterBackupCredentialName(c.Name)}, &corev1.Secret{})
	}
	if apierrors.IsNotFound(err) {
		view.SecondLocation, view.SecondLocationMessage = "Unavailable", why
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading Secret %s: %w", name, err)
	}
	return nil
}
