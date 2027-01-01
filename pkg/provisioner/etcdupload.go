package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	EtcdUploadSecret                                = "kubehenge-etcd-s3"                   //nolint:gosec // a Secret's name, not a credential
	etcdUploadSecretType          corev1.SecretType = "etcd.k3s.cattle.io/s3-config-secret" //nolint:gosec // a Secret's type, not a credential
	etcdUploadInstalledAnnotation                   = "kubehenge.dev/etcd-upload-installed"
	etcdUploadDropIn                                = "60-kubehenge-etcd-s3.yaml"
	defaultS3Endpoint                               = "s3.amazonaws.com"
	defaultS3Region                                 = "us-east-1"
	schemeHTTPS                                     = "https"
)

func uploads(d templates.Distribution) bool {
	return d == templates.RKE2 || d == templates.K3s
}

func EtcdUploadPrefix(prefix, namespace, cluster string, d templates.Distribution) string {
	return targetFolder(prefix, namespace, cluster, string(d)+"-etcd")
}

func etcdUploadData(t *BackupTarget, folder string, creds map[string][]byte) (map[string][]byte, error) {
	endpoint, insecure := defaultS3Endpoint, false
	if t.Endpoint != "" {
		u, err := t.endpointURL()
		if err != nil {
			return nil, err
		}
		endpoint, insecure = u.Host, u.Scheme == schemeHTTP
	}
	data := map[string][]byte{
		"etcd-s3-endpoint":        []byte(endpoint),
		"etcd-s3-skip-ssl-verify": []byte(strconv.FormatBool(false)),
		"etcd-s3-insecure":        []byte(strconv.FormatBool(insecure)),
		"etcd-s3-bucket":          []byte(t.Bucket),
		"etcd-s3-folder":          []byte(folder),
		"etcd-s3-region":          []byte(cmp.Or(t.Region, defaultS3Region)),
		"etcd-s3-access-key":      []byte(strings.TrimSpace(string(creds[backupAccessKeyID]))),
		"etcd-s3-secret-key":      []byte(strings.TrimSpace(string(creds[backupSecretAccessKey]))),
	}
	if t.CACertificate != "" {
		data["etcd-s3-endpoint-ca"] = []byte(t.CACertificate)
	}
	return data, nil
}

func checkEtcdUpload(c *clusterv1.Cluster, s *EtcdSnapshots) error {
	if !s.DistributionUpload {
		return nil
	}
	if !uploads(distributionOf(c)) {
		return fmt.Errorf("etcdSnapshots: distributionUpload works on RKE2 and k3s only, not %s", distributionOf(c))
	}
	if !s.Enabled {
		return errors.New("etcdSnapshots: distributionUpload needs etcd snapshots switched on")
	}
	if s.Target == VolumeTarget {
		return errors.New("etcdSnapshots: distributionUpload needs a target: the servers upload to a bucket, never to the backup volume")
	}
	return nil
}

func (r *Reconciler) reconcileEtcdUpload(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	d := distributionOf(cluster)
	if !uploads(d) {
		return false, nil
	}
	s, err := EtcdSnapshotsOf(cluster)
	if err != nil {
		return false, err
	}
	keys, err := r.backupKeys(ctx, cluster, s.Enabled && s.DistributionUpload)
	if err != nil || keys == nil {
		return false, err
	}
	installed := keys.Annotations[etcdUploadInstalledAnnotation] == strconv.FormatBool(true)
	if !s.Enabled || !s.DistributionUpload {
		if !installed {
			return false, nil
		}
		return r.removeEtcdUpload(ctx, cluster, keys)
	}
	target, found, err := r.backupTarget(ctx, cluster, s.Target)
	if err != nil {
		return false, err
	}
	if !found {
		r.holdEtcdUpload(ctx, cluster, fmt.Sprintf("backup target %q does not exist", s.Target))
		return false, nil
	}
	b, _, err := optionalVariable[Backups](cluster, backupsVariable)
	if err != nil {
		return false, err
	}
	creds, missing, err := r.handedCredential(ctx, cluster, &b, s.Target)
	if err != nil {
		return false, err
	}
	if missing != "" {
		r.holdEtcdUpload(ctx, cluster, missing)
		return false, nil
	}
	data, err := etcdUploadData(&target, EtcdUploadPrefix(target.Prefix, cluster.Namespace, cluster.Name, d), creds)
	if err != nil {
		r.holdEtcdUpload(ctx, cluster, err.Error())
		return false, nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	if err = r.markEtcdUpload(ctx, keys); err != nil {
		return false, err
	}
	secret := &corev1.Secret{Namespace: metav1.NamespaceSystem, Name: EtcdUploadSecret}
	_, err = controllerutil.CreateOrUpdate(ctx, workload.client, secret, func() error {
		secret.Type, secret.Data = etcdUploadSecretType, data
		return nil
	})
	if err != nil {
		r.Remotes.forget(cluster)
		return false, fmt.Errorf("applying Secret %s/%s: %w", metav1.NamespaceSystem, EtcdUploadSecret, err)
	}
	return false, r.noteTargetKey(ctx, cluster, &b, creds)
}

func (r *Reconciler) markEtcdUpload(ctx context.Context, keys *corev1.Secret) error {
	if keys.Annotations[etcdUploadInstalledAnnotation] == strconv.FormatBool(true) {
		return nil
	}
	return r.patchKeys(ctx, keys, func(k *corev1.Secret) {
		metav1.SetMetaDataAnnotation(&k.ObjectMeta, etcdUploadInstalledAnnotation, strconv.FormatBool(true))
	})
}

func (r *Reconciler) removeEtcdUpload(ctx context.Context, cluster *clusterv1.Cluster, keys *corev1.Secret) (bool, error) {
	if uploading, err := r.serversUpload(ctx, cluster); err != nil || uploading {
		return uploading, err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	secret := &corev1.Secret{Namespace: metav1.NamespaceSystem, Name: EtcdUploadSecret}
	if err := workload.client.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
		r.Remotes.forget(cluster)
		return false, fmt.Errorf("deleting Secret %s/%s: %w", metav1.NamespaceSystem, EtcdUploadSecret, err)
	}
	return false, r.patchKeys(ctx, keys, func(k *corev1.Secret) { delete(k.Annotations, etcdUploadInstalledAnnotation) })
}

func (r *Reconciler) serversUpload(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	var machines clusterv1.MachineList
	err := r.Client.List(ctx, &machines, client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if err != nil {
		return false, fmt.Errorf("listing the control-plane machines: %w", err)
	}
	for i := range machines.Items {
		m := &machines.Items[i]
		name := m.Spec.Bootstrap.DataSecretName
		if name == nil || *name == "" {
			return true, nil
		}
		data := &corev1.Secret{}
		err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: *name}, data)
		switch {
		// Cluster API deletes the bootstrap data only after the machine's VM.
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return false, fmt.Errorf("reading machine %s's bootstrap data: %w", m.Name, err)
		case strings.Contains(string(data.Data["value"]), etcdUploadDropIn):
			return true, nil
		}
	}
	return false, nil
}

func (r *Reconciler) patchKeys(ctx context.Context, keys *corev1.Secret, change func(*corev1.Secret)) error {
	patch := client.MergeFrom(keys.DeepCopy())
	change(keys)
	if err := r.Client.Patch(ctx, keys, patch); err != nil {
		return fmt.Errorf("marking the backup keys: %w", err)
	}
	return nil
}

func (r *Reconciler) holdEtcdUpload(ctx context.Context, cluster *clusterv1.Cluster, message string) {
	ctrl.LoggerFrom(ctx).V(1).Info("holding the distribution's etcd upload: " + message)
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "EtcdUploadHeld", "UploadEtcdSnapshots", "%s", message)
	}
}
