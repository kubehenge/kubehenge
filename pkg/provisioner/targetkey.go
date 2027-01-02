package provisioner

import (
	"context"
	"fmt"
	"slices"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const BackupTargetLabel = "kubehenge.dev/backup-target"

func TargetKeySecretName(target string) string { return "kubehenge-backup-target-" + target }

const (
	TargetKeyHandedAnnotation       = "kubehenge.dev/target-key-handed"
	secondTargetKeyHandedAnnotation = "kubehenge.dev/second-target-key-handed"
)

const credentialVersion = "resourceVersion"

func (r *Reconciler) noteTargetKey(ctx context.Context, cluster *clusterv1.Cluster, b *Backups, creds map[string][]byte) error {
	return r.noteHandedKey(ctx, cluster, b, creds, TargetKeyHandedAnnotation)
}

func (r *Reconciler) noteSecondTargetKey(ctx context.Context, cluster *clusterv1.Cluster, b *Backups, creds map[string][]byte) error {
	return r.noteHandedKey(ctx, cluster, b, creds, secondTargetKeyHandedAnnotation)
}

func (r *Reconciler) noteHandedKey(ctx context.Context, cluster *clusterv1.Cluster, b *Backups, creds map[string][]byte, annotation string) error {
	version := string(creds[credentialVersion])
	if !b.SharedCredential || version == "" || cluster.Annotations[annotation] == version {
		return nil
	}
	marked := cluster.DeepCopy()
	metav1.SetMetaDataAnnotation(&marked.ObjectMeta, annotation, version)
	if err := r.Client.Patch(ctx, marked, client.MergeFrom(cluster)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("recording the target's key: %w", err)
	}
	return nil
}

func HandedTargetKey(c *clusterv1.Cluster, target string) bool {
	b, _, err := optionalVariable[Backups](c, backupsVariable)
	if err != nil || !b.SharedCredential {
		return false
	}
	s, err := EtcdSnapshotsOf(c)
	return b.Enabled && (b.ExistingSecret == "" && b.Target == target || b.SecondTarget == target) ||
		err == nil && s.Enabled && s.DistributionUpload && s.Target == target
}

func HandedKeyVersion(c *clusterv1.Cluster, target string) string {
	if b, _, err := optionalVariable[Backups](c, backupsVariable); err == nil && b.SecondTarget == target {
		return c.Annotations[secondTargetKeyHandedAnnotation]
	}
	return c.Annotations[TargetKeyHandedAnnotation]
}

func NewTargetKeys(old, c *clusterv1.Cluster) ([]string, error) {
	taken := func(c *clusterv1.Cluster) ([]string, error) {
		b, _, err := optionalVariable[Backups](c, backupsVariable)
		if err != nil || !b.SharedCredential {
			return nil, err
		}
		targets, err := BackupTargetsInUse(c)
		// the controller makes the services cluster's keys itself
		return slices.DeleteFunc(targets, func(t string) bool { return t == ServicesTargetName }), err
	}
	now, err := taken(c)
	if err != nil || old == nil {
		return now, err
	}
	was, err := taken(old)
	if err != nil {
		return now, nil //nolint:nilerr // what cannot be read took no key
	}
	return slices.DeleteFunc(now, func(t string) bool { return slices.Contains(was, t) }), nil
}

func (v *ClusterValidator) validateTargetKeyRight(ctx context.Context, old, c *clusterv1.Cluster) field.ErrorList {
	targets, err := NewTargetKeys(old, c)
	if err != nil || len(targets) == 0 {
		return nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil
	}
	for _, account := range []string{controllerAccount, uiServiceAccount} {
		if req.UserInfo.Username == "system:serviceaccount:"+v.Hooks.ClassNamespace+":"+account {
			return nil
		}
	}
	path := field.NewPath("spec", "topology", "variables").Key(backupsVariable)
	for _, target := range targets {
		secret := TargetKeySecretName(target)
		review := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
			User: req.UserInfo.Username, Groups: req.UserInfo.Groups, UID: req.UserInfo.UID,
			Extra: extraOf(req.UserInfo.Extra),
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: v.Hooks.CredentialNamespace, Verb: "get", Resource: "secrets", Name: secret,
			},
		}}
		if err := v.Hooks.Client.Create(ctx, review); err != nil {
			return field.ErrorList{field.InternalError(path, fmt.Errorf("checking your right to the target's key: %w", err))}
		}
		if !review.Status.Allowed {
			return field.ErrorList{field.Forbidden(path, "sharedCredential needs the right to get the Secret "+
				v.Hooks.CredentialNamespace+"/"+secret+", since the target's key goes into the cluster")}
		}
	}
	return nil
}
