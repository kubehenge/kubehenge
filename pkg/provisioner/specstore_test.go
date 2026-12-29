package provisioner_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestTheApplianceStoresAndReSealsASpecInAnS3Target(t *testing.T) {
	t.Parallel()
	store := provisioner.OpenFakeS3(t)
	a := &appliance.Appliance{
		Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler),
		OpenStore: func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) { return store, nil },
	}
	for name, content := range map[string]string{
		"management/settings.json":  `{"backupTargets":[{"name":"offsite"}]}`,
		"etcd-backup/settings.json": `{"target":"offsite"}`,
		"etcd-backup/keys.json":     `{}`,
	} {
		file := filepath.Join(a.Dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	build := func(seal provisioner.SecretSealer) ([]byte, error) {
		return provisioner.ClusterSpecYAML(&clusterv1.Cluster{Name: "web", Namespace: "default"},
			[]client.Object{&corev1.Secret{
				Name: "web-token", Namespace: "default",
				Data: map[string][]byte{"token": []byte("hunter2")},
			}}, seal)
	}
	if err := a.StoreClusterSpec(ctx, "default", "web", build); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RotateSpecKey(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := store.Get(ctx, provisioner.ClusterSpecKey("", "default", "web"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := provisioner.ParseSpecSecrets(raw)
	if err != nil || len(secrets) != 1 {
		t.Fatalf("read back %d Secrets, %v", len(secrets), err)
	}
	if _, err = a.OpenSpecSecret(secrets[0].Sealed); err != nil {
		t.Error(err)
	}
}
