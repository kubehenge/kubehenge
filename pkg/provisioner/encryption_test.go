package provisioner

import (
	"bytes"
	"context"
	"encoding/base64"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

func TestReconcileKeepsTheKubeadmEncryptionKey(t *testing.T) {
	t.Parallel()
	c := cluster(
		clusterv1.ClusterVariable{Name: "storage", Value: apiextensionsv1.JSON{Raw: []byte(`"local-lvm"`)}},
		clusterv1.ClusterVariable{Name: "cni", Value: apiextensionsv1.JSON{Raw: []byte(`"cilium"`)}},
	)
	c.Spec.Topology.ClassRef.Name = "kubehenge-kubeadm"
	r, kube := newReconciler(t, &fakeCloud{}, c)
	read := func() []byte {
		t.Helper()
		if err := reconcile(t, r, c); err != nil {
			t.Fatal(err)
		}
		s := &corev1.Secret{}
		if err := kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "web-encryption"}, s); err != nil {
			t.Fatal(err)
		}
		if len(s.OwnerReferences) != 1 || s.OwnerReferences[0].Name != "web" {
			t.Errorf("the key outlives its cluster: %v", s.OwnerReferences)
		}
		return s.Data[encryptionConfigKey]
	}
	first := read()
	config := map[string]any{}
	if err := yaml.Unmarshal(first, &config); err != nil {
		t.Fatalf("%v:\n%s", err, first)
	}
	key := lookup[map[string]any](t, config, "resources", 0, "providers", 0, "secretbox", "keys", 0)
	if raw, err := base64.StdEncoding.DecodeString(lookup[string](t, key, "secret")); err != nil || len(raw) != secretboxKeyBytes {
		t.Errorf("a secretbox key of %d bytes: %v", len(raw), err)
	}
	key["secret"] = "the key"
	want := map[string]any{
		"apiVersion": "apiserver.config.k8s.io/v1",
		"kind":       "EncryptionConfiguration",
		"resources": []any{map[string]any{
			"resources": []any{"secrets"},
			"providers": []any{map[string]any{"secretbox": map[string]any{"keys": []any{
				map[string]any{"name": "key1", "secret": "the key"},
			}}}},
		}},
	}
	if !reflect.DeepEqual(config, want) {
		t.Errorf("configuration:\n%s", first)
	}
	if again := read(); !bytes.Equal(again, first) {
		t.Error("the key was replaced, and with it every Secret the cluster wrote became unreadable")
	}
}

func TestReconcileMakesNoEncryptionKeyWhereTheDistributionHasItsOwn(t *testing.T) {
	t.Parallel()
	c := storageCluster()
	r, kube := newReconciler(t, &fakeCloud{}, c)
	if err := reconcile(t, r, c); err != nil {
		t.Fatal(err)
	}
	err := kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "web-encryption"}, &corev1.Secret{})
	if err == nil {
		t.Error("an RKE2 cluster got a key it does not use")
	}
}

// A key that went once the control plane is up is never made again, since a new one could not read
// what etcd holds. The cluster is held until the Secret is back.
func TestReconcileHoldsAClusterWhoseEncryptionKeyWentAfterInitialisation(t *testing.T) {
	t.Parallel()
	c := cluster(
		clusterv1.ClusterVariable{Name: "storage", Value: apiextensionsv1.JSON{Raw: []byte(`"local-lvm"`)}},
		clusterv1.ClusterVariable{Name: "cni", Value: apiextensionsv1.JSON{Raw: []byte(`"cilium"`)}},
	)
	c.Spec.Topology.ClassRef.Name = "kubehenge-kubeadm"
	r, kube := newReconciler(t, &fakeCloud{}, c)
	recorder := events.NewFakeRecorder(10)
	r.Events = recorder
	ctx := context.Background()
	key := client.ObjectKey{Namespace: "team-a", Name: "web-encryption"}
	if err := reconcile(t, r, c); err != nil {
		t.Fatal(err)
	}
	made := &corev1.Secret{}
	if err := kube.Get(ctx, key, made); err != nil {
		t.Fatalf("no key made before initialisation: %v", err)
	}
	held := func() bool {
		t.Helper()
		got := &clusterv1.Cluster{}
		if err := kube.Get(ctx, client.ObjectKeyFromObject(c), got); err != nil {
			t.Fatal(err)
		}
		return meta.IsStatusConditionTrue(got.Status.Conditions, EncryptionKeyGoneCondition)
	}
	if held() {
		t.Fatal("held with the key there")
	}
	got := &clusterv1.Cluster{}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(c), got); err != nil {
		t.Fatal(err)
	}
	got.Status.Initialization.ControlPlaneInitialized = new(true)
	if err := kube.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := kube.Delete(ctx, made); err != nil {
		t.Fatal(err)
	}
	if err := reconcile(t, r, c); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, key, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Errorf("a new key made for a cluster that has Secrets in etcd: %v", err)
	}
	if !held() {
		t.Error("the cluster is not held")
	}
	if !eventSaying(recorder, "Secret web-encryption") {
		t.Error("no event saying the Secret is gone")
	}
	restored := &corev1.Secret{Namespace: "team-a", Name: "web-encryption", Data: made.Data}
	if err := kube.Create(ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := reconcile(t, r, c); err != nil {
		t.Fatal(err)
	}
	if held() {
		t.Error("still held with the key restored")
	}
	if err := kube.Get(ctx, key, restored); err != nil || !bytes.Equal(restored.Data[encryptionConfigKey], made.Data[encryptionConfigKey]) {
		t.Errorf("the restored key changed: %v", err)
	}
	restored.Data = nil
	if err := kube.Update(ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := reconcile(t, r, c); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(c), got); err != nil {
		t.Fatal(err)
	}
	if cond := meta.FindStatusCondition(got.Status.Conditions, EncryptionKeyGoneCondition); cond == nil || cond.Reason != "SecretUnreadable" {
		t.Errorf("an emptied key gives the condition %+v", cond)
	}
}
