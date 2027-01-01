package provisioner

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	BackupSourceAnnotation = "kubehenge.dev/backups-of"
	VolumeDataAnnotation   = "kubehenge.dev/volume-data"
)

const (
	maxBackupSources          = 10
	sourceLocationPrefix      = "cluster-"
	plainSourceLocationPrefix = "plain-cluster-"
	sourceSSECPrefix          = veleroSSECSecret + "-"
)

func SourceLocation(source string) string { return sourceLocationPrefix + source }

type backupSource struct {
	name       string
	sseC       []byte
	plain      bool
	volumeData bool
}

func (b *Backups) checkReadFrom(cluster string) error {
	if len(b.ReadFrom) > maxBackupSources {
		return fmt.Errorf("backups: readFrom names at most %d clusters", maxBackupSources)
	}
	seen := map[string]bool{}
	for _, s := range b.ReadFrom {
		switch {
		case len(validation.IsDNS1123Label(s)) > 0:
			return fmt.Errorf("backups: readFrom: %q is not a cluster's name", s)
		case s == cluster:
			return errors.New("backups: readFrom names the cluster itself, whose backups it reads anyway")
		case seen[s]:
			return fmt.Errorf("backups: readFrom names %s twice", s)
		}
		seen[s] = true
	}
	return nil
}

func sourceKeys(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster, target, source string) (*corev1.Secret, string, error) {
	keys := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: BackupKeysSecretName(source)}, keys)
	switch {
	case apierrors.IsNotFound(err):
		return nil, fmt.Sprintf("cluster %s has no backup keys beside it, so it has no backups to read", source), nil
	case err != nil:
		return nil, "", fmt.Errorf("reading the backup keys of %s: %w", source, err)
	case len(keys.Data[BackupKeysKeySSEC]) != sseCKeyBytes || len(keys.Data[BackupKeysKeyRepository]) == 0:
		return nil, fmt.Sprintf("the Secret %s holds no backup keys", BackupKeysSecretName(source)), nil
	}
	other := &clusterv1.Cluster{}
	err = c.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: source}, other)
	switch {
	case apierrors.IsNotFound(err):
		return keys, "", nil
	case err != nil:
		return nil, "", fmt.Errorf("reading cluster %s: %w", source, err)
	}
	b, _, err := optionalVariable[Backups](other, backupsVariable)
	if err != nil {
		return nil, fmt.Sprintf("whether cluster %s backs up to target %s cannot be told: %v", source, target, err), nil
	}
	if b.Target != target && b.SecondTarget != target {
		return nil, fmt.Sprintf("cluster %s does not back up to target %s", source, target), nil
	}
	return keys, "", nil
}

func checkBackupSources(ctx context.Context, c client.Reader, old, cluster *clusterv1.Cluster) error {
	b, _, err := optionalVariable[Backups](cluster, backupsVariable)
	if err != nil || !b.Enabled {
		return err
	}
	var before []string
	if old != nil {
		if was, _, werr := optionalVariable[Backups](old, backupsVariable); werr == nil && was.Target == b.Target {
			before = was.ReadFrom
		}
	}
	for _, s := range b.ReadFrom {
		if slices.Contains(before, s) || len(validation.IsDNS1123Label(s)) > 0 {
			continue
		}
		_, why, err := sourceKeys(ctx, c, cluster, b.Target, s)
		if err != nil {
			return err
		}
		if why != "" {
			return errors.New("backups: readFrom: " + why)
		}
	}
	return nil
}

func sourceRepository(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster) ([]byte, error) {
	b, _, err := optionalVariable[Backups](cluster, backupsVariable)
	if err != nil {
		return nil, err
	}
	for _, s := range b.ReadFrom {
		keys, why, err := sourceKeys(ctx, c, cluster, b.Target, s)
		if err != nil {
			return nil, err
		}
		if why == "" {
			return keys.Data[BackupKeysKeyRepository], nil
		}
	}
	return nil, nil
}

func (r *Reconciler) backupSources(ctx context.Context, cluster *clusterv1.Cluster, b *Backups) ([]backupSource, error) {
	if len(b.ReadFrom) == 0 {
		return nil, nil
	}
	own, err := r.backupKeys(ctx, cluster, false)
	if err != nil {
		return nil, err
	}
	var out []backupSource
	for _, name := range b.ReadFrom {
		keys, why, err := sourceKeys(ctx, r.Client, cluster, b.Target, name)
		if err != nil {
			return nil, err
		}
		if why != "" {
			r.holdBackups(ctx, cluster, "BackupSourceRefused", "not reading the backups of "+name+": "+why)
			continue
		}
		shared := own != nil && subtle.ConstantTimeCompare(own.Data[BackupKeysKeyRepository], keys.Data[BackupKeysKeyRepository]) == 1
		used := append(usedModes(keys), secondModes(keys)...)
		s := backupSource{name: name, volumeData: shared, plain: slices.Contains(used, modePlain)}
		if len(used) == 0 || slices.Contains(used, modeSSEC) {
			s.sseC = keys.Data[BackupKeysKeySSEC]
		}
		out = append(out, s)
	}
	return out, nil
}

var veleroBackupGVK = schema.GroupVersionKind{Group: veleroAPIGroup, Version: "v1", Kind: "Backup"}

func goneLocation(location string, wanted map[string]bool, second string) bool {
	name, ok := strings.CutPrefix(strings.TrimPrefix(location, veleroPlainLocation+"-"), sourceLocationPrefix)
	return ok && !wanted[name] || second == "" && SecondBackupLocation(location)
}

func removeOldSources(ctx context.Context, workload client.Client, sources []backupSource, second string) error {
	wanted := map[string]bool{}
	for _, s := range sources {
		wanted[s.name] = true
	}
	secrets := &corev1.SecretList{}
	if err := workload.List(ctx, secrets, client.InNamespace(VeleroNamespace)); err != nil {
		return fmt.Errorf("listing the Secrets in %s: %w", VeleroNamespace, err)
	}
	for i := range secrets.Items {
		s := &secrets.Items[i]
		if name, ok := strings.CutPrefix(s.Name, sourceSSECPrefix); ok && !wanted[name] {
			if err := client.IgnoreNotFound(workload.Delete(ctx, s)); err != nil {
				return fmt.Errorf("deleting Secret %s/%s: %w", VeleroNamespace, s.Name, err)
			}
		}
	}
	backups := &unstructured.UnstructuredList{}
	backups.SetGroupVersionKind(veleroBackupGVK.GroupVersion().WithKind(veleroBackupGVK.Kind + "List"))
	err := workload.List(ctx, backups, client.InNamespace(VeleroNamespace))
	if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing Velero's backups: %w", err)
	}
	for i := range backups.Items {
		o := &backups.Items[i]
		location, _, _ := unstructured.NestedString(o.Object, "spec", "storageLocation")
		if goneLocation(location, wanted, second) {
			if err := client.IgnoreNotFound(workload.Delete(ctx, o)); err != nil {
				return fmt.Errorf("deleting backup %s: %w", o.GetName(), err)
			}
		}
	}
	return nil
}
