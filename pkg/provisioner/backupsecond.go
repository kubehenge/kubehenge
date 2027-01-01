package provisioner

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	VeleroSecondSchedule          = VeleroSchedule + "-second"
	veleroSecondLocation          = "second"
	veleroSecondPlainLocation     = "second-plain"
	veleroSecondCredentialsSecret = "velero-second-credentials" //nolint:gosec // a Secret's name, not a credential
	secondCredentialPurpose       = "backup-second"

	noSecondBackupCredential = "no access key of the cluster's own for the second backup target: type one in for it, " +
		"or set backups.sharedCredential to take the target's"
)

func SecondBackupLocation(name string) bool {
	return name == veleroSecondLocation || name == veleroSecondPlainLocation
}

func secondLocationName(name string) string {
	if name == veleroPlainLocation {
		return veleroSecondPlainLocation
	}
	return veleroSecondLocation
}

func secondLocations(t *BackupTarget, cluster *clusterv1.Cluster, used []string) []any {
	locations := ownLocations(t, cluster, used)
	for _, l := range locations {
		if m, ok := l.(map[string]any); ok {
			m["name"], m[defaultKey] = secondLocationName(fmt.Sprint(m["name"])), false
			m["credential"] = map[string]any{"name": veleroSecondCredentialsSecret, "key": veleroCredentialsKey}
		}
	}
	return locations
}

func withSecondSchedule(schedules map[string]any, second *BackupTarget) {
	first, ok := schedules[strings.TrimPrefix(VeleroSchedule, veleroRelease+"-")].(map[string]any)
	if !ok {
		return
	}
	template, ok := first[podTemplateKey].(map[string]any)
	if !ok {
		return
	}
	copied := maps.Clone(template)
	copied["storageLocation"] = secondLocationName(currentLocation(second))
	schedules[strings.TrimPrefix(VeleroSecondSchedule, veleroRelease+"-")] = map[string]any{"schedule": first["schedule"], podTemplateKey: copied}
}

func (r *Reconciler) secondTarget(ctx context.Context, cluster *clusterv1.Cluster, name string) (*BackupTarget, error) {
	if name == "" {
		return nil, nil //nolint:nilnil // no second target is chosen
	}
	t, found, err := r.backupTarget(ctx, cluster, name)
	if err != nil {
		return nil, err
	}
	if !found {
		r.holdBackups(ctx, cluster, "BackupTargetMissing", fmt.Sprintf("second backup target %q does not exist", name))
		return nil, nil //nolint:nilnil // the first target goes on alone
	}
	return &t, nil
}

func (r *Reconciler) secondBackupsWait(ctx context.Context, cluster *clusterv1.Cluster, b *Backups, keys *corev1.Secret) (map[string][]byte, error) {
	if b.SecondTarget == "" {
		return nil, nil //nolint:nilnil // no second target is chosen
	}
	t, found, err := r.backupTarget(ctx, cluster, b.SecondTarget)
	if err != nil || !found {
		return nil, err
	}
	if err = r.markBackupsInstalled(ctx, keys, modeOf(&t)); err != nil {
		return nil, err
	}
	creds, missing, err := r.secondCredential(ctx, cluster, b)
	if err != nil {
		return nil, err
	}
	if missing != "" {
		r.holdBackups(ctx, cluster, "BackupCredentialMissing", "second target "+b.SecondTarget+": "+missing)
		return nil, nil //nolint:nilnil // the first target goes on alone
	}
	return creds, nil
}

func (r *Reconciler) secondCredential(ctx context.Context, cluster *clusterv1.Cluster, b *Backups) (map[string][]byte, string, error) {
	if b.SharedCredential {
		return r.handedCredential(ctx, cluster, b, b.SecondTarget)
	}
	creds, missing, err := readBackupCredential(ctx, r.Client, cluster.Namespace, SecondBackupCredentialName(cluster.Name))
	if err == nil && creds == nil && missing == "" {
		missing = noSecondBackupCredential
	}
	return creds, missing, err
}

func SecondBackupCredentialName(cluster string) string {
	return CredentialName(cluster, secondCredentialPurpose)
}

func (b *Backups) checkSecondTarget() error {
	if b.SecondTarget != "" && b.SecondTarget == b.Target {
		return fmt.Errorf("backups: secondTarget is %s, the target itself. Name another one", b.Target)
	}
	return nil
}

func (ts *ClusterTargets) downloadTarget(ctx context.Context, cluster *clusterv1.Cluster, b *Backups, of, link string) (BackupTarget, error) {
	target, found, err := classTarget(ctx, ts.Client, ts.ClassNamespace, cluster, b.Target)
	if err != nil {
		return target, err
	}
	if b.SecondTarget != "" && (!found || !target.holds(link, cluster.Namespace, of)) {
		second, there, serr := classTarget(ctx, ts.Client, ts.ClassNamespace, cluster, b.SecondTarget)
		if serr != nil {
			return second, serr
		}
		if there && second.holds(link, cluster.Namespace, of) {
			return second, nil
		}
	}
	if !found {
		return target, fmt.Errorf("backup target %q is not one an administrator set", b.Target)
	}
	return target, nil
}

func (t *BackupTarget) holds(link, namespace, cluster string) bool {
	u, err := url.Parse(link)
	if err != nil || !t.serves(link) {
		return false
	}
	folders := []string{BackupPrefix(t.Prefix, namespace, cluster), plainBackupPrefix(t.Prefix, namespace, cluster)}
	return slices.ContainsFunc(folders, func(folder string) bool {
		return strings.HasPrefix(u.Path, "/"+t.Bucket+"/"+folder+"/") ||
			strings.HasPrefix(u.Host, t.Bucket+".") && strings.HasPrefix(u.Path, "/"+folder+"/")
	})
}
