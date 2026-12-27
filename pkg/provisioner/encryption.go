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

// encryptionConfigKey is the key of the Secret's data that kubeadm's ClusterClass writes to every
// control-plane node as the API server's encryption configuration.
const encryptionConfigKey = "encryption-config.yaml"

// secretboxKeyBytes is the size of a secretbox key, which XSalsa20 takes.
const secretboxKeyBytes = 32

// EncryptionKeyGoneCondition on a Cluster is true while the Secret with its etcd encryption key is
// gone from an initialised control plane.
const EncryptionKeyGoneCondition = "EncryptionKeyGone"

func encryptionSecretName(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-encryption"
}

// ensureEncryption makes the key a kubeadm cluster's API servers encrypt Secrets in etcd with.
// RKE2 and k3s make their own. It is made once and never replaced: Secrets written under one key
// cannot be read with another. Once the control plane is initialised, a missing key holds the
// cluster until it is restored.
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

// encryptionConfig is an EncryptionConfiguration with a new secretbox key, which the CIS benchmark
// accepts, as it does aescbc, and secretbox authenticates what it encrypts.
func encryptionConfig() ([]byte, error) {
	key := make([]byte, secretboxKeyBytes)
	_, _ = rand.Read(key) // crypto/rand.Read never fails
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
