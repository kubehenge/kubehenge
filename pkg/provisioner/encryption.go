package provisioner

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const encryptionConfigKey = "encryption-config.yaml"

const secretboxKeyBytes = 32

const EncryptionKeyGoneCondition = "EncryptionKeyGone"

func encryptionSecretName(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-encryption"
}

func (r *Reconciler) ensureEncryption(ctx context.Context, cluster *clusterv1.Cluster) error {
	if distributionOf(cluster) != templates.Kubeadm {
		return nil
	}
	if initialised := cluster.Status.Initialization.ControlPlaneInitialized; initialised != nil && *initialised {
		got := &corev1.Secret{}
		err := liveOr(r.Reader, r.Client).Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: encryptionSecretName(cluster)}, got)
		if apierrors.IsNotFound(err) || err == nil && len(got.Data[encryptionConfigKey]) == 0 {
			return r.holdKeys(ctx, cluster, EncryptionKeyGoneCondition, &KeysGoneError{
				Secret: encryptionSecretName(cluster), What: "the cluster's etcd encryption key",
				Loss: "A new key could not read what etcd holds", Unreadable: err == nil,
			})
		}
		if err != nil {
			return fmt.Errorf("reading the cluster's encryption key: %w", err)
		}
	}
	if _, err := keepCondition(ctx, r.Client, r.Reader, cluster, EncryptionKeyGoneCondition, nil); err != nil {
		return err
	}
	s := &corev1.Secret{Namespace: cluster.Namespace, Name: encryptionSecretName(cluster)}
	var failed error
	err := applyOwned(ctx, r.Client, cluster, s, func(got *corev1.Secret) {
		if len(got.Data[encryptionConfigKey]) > 0 {
			return
		}
		config, err := encryptionConfig()
		if err != nil {
			failed = err
			return
		}
		got.Type = corev1.SecretTypeOpaque
		got.Data = map[string][]byte{encryptionConfigKey: config}
	})
	if failed != nil {
		return failed
	}
	return err
}

func encryptionConfig() ([]byte, error) {
	key := make([]byte, secretboxKeyBytes)
	_, _ = rand.Read(key)
	config, err := yaml.Marshal(map[string]any{
		apiVersionKey: "apiserver.config.k8s.io/v1",
		"kind":        "EncryptionConfiguration",
		"resources": []any{map[string]any{
			"resources": []string{"secrets"},
			"providers": []any{map[string]any{
				"secretbox": map[string]any{"keys": []any{map[string]any{
					"name": "key1", "secret": base64.StdEncoding.EncodeToString(key),
				}}},
			}},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("writing the encryption configuration: %w", err)
	}
	return config, nil
}
