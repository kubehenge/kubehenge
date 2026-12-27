//go:build integration

package provisioner

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const interfaceNamespace = InterfaceNamespace

func credential(cluster, purpose string, data map[string][]byte) *corev1.Secret {
	labels := map[string]string{CredentialLabel: purpose}
	if cluster != "" {
		labels[CredentialClusterLabel] = cluster
	}
	return &corev1.Secret{
		Namespace: interfaceNamespace, Name: CredentialName(cluster, purpose), Labels: labels,
		Type: CredentialType, Data: data,
	}
}

// TestIntegrationInterfaceClusterSecrets holds the interface's account to what it writes of a
// cluster's own Secrets: its deploy key, the backup keys of a removed cluster, and a spec's Secrets.
func TestIntegrationInterfaceClusterSecrets(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ctx := context.Background()
	ui, err := client.New(interfaceAccount(cfg), client.Options{Scheme: admin.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	secret := func(name string, labels map[string]string) *corev1.Secret {
		return &corev1.Secret{
			Namespace: interfaceNamespace, Name: name, Labels: labels,
			Type: corev1.SecretTypeOpaque, Data: map[string][]byte{identityKey: []byte("key")},
		}
	}
	owned := secret(GitOpsSecretName("one"), nil)
	owned.OwnerReferences = []metav1.OwnerReference{{APIVersion: clusterv1.GroupVersion.String(), Kind: clusterv1.ClusterKind, Name: "one", UID: "uid-one"}}
	const hostKey = "git.example.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"
	owned.Data[newKnownHostsKey] = []byte(hostKey)
	keys := secret(BackupKeysSecretName("one"), map[string]string{clusterv1.ClusterNameLabel: "one"})
	stray := secret("other-gitops", nil)
	ca := secret("one-ca", map[string]string{clusterv1.ClusterNameLabel: "one"})
	for _, s := range []*corev1.Secret{owned, keys, stray, ca} {
		if err := admin.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	waitForCredentialPolicy(t, ui, admin, interfaceNamespace)

	if err := RotateDeployKey(ctx, ui, interfaceNamespace, "one"); err != nil {
		t.Errorf("rotating the deploy key: %v", err)
	}
	if err := TrustHostKey(ctx, ui, interfaceNamespace, "one", HostKeyFingerprints([]byte(hostKey))); err != nil {
		t.Errorf("trusting the host's new key: %v", err)
	}
	if err := ui.Delete(ctx, keys); err != nil {
		t.Errorf("deleting a removed cluster's backup keys: %v", err)
	}

	c := &clusterv1.Cluster{Namespace: interfaceNamespace, Name: "two"}
	restored := []*corev1.Secret{secret("two-mine", map[string]string{ClusterSpecClusterLabel: "two"})}
	for _, name := range ClusterSpecSecretNames(c) {
		if !strings.HasPrefix(name, "two.") || name == IngressCAName("two") {
			restored = append(restored, secret(name, nil))
		}
	}
	for _, s := range restored {
		MarkRestored(s, "two")
		if err := ui.Create(ctx, s); err != nil {
			t.Errorf("restoring %s: %v", s.Name, err)
		} else if err := ui.Delete(ctx, s); err != nil {
			t.Errorf("removing the restored %s: %v", s.Name, err)
		}
	}

	refused := func(what string, err error) {
		t.Helper()
		if !apierrors.IsInvalid(err) {
			t.Errorf("%s: %v, want refused", what, err)
		}
	}
	for _, name := range []string{"one-ca", "other-gitops"} {
		got := &corev1.Secret{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: interfaceNamespace, Name: name}, got); err != nil {
			t.Fatal(err)
		}
		got.Data[identityKey] = []byte("taken")
		refused("changing "+name, ui.Update(ctx, got))
		refused("deleting "+name, ui.Delete(ctx, got))
	}
	got := &corev1.Secret{}
	if err := admin.Get(ctx, client.ObjectKeyFromObject(owned), got); err != nil {
		t.Fatal(err)
	}
	got.Labels = map[string]string{CredentialLabel: "gitops"}
	refused("relabelling the deploy key", ui.Update(ctx, got))
	refused("deleting the deploy key", ui.Delete(ctx, owned))
	for what, s := range map[string]*corev1.Secret{
		"a CA no spec restores":   secret("two-ca", nil),
		"a restored kubeconfig":   secret("two-kubeconfig", map[string]string{ClusterSpecClusterLabel: "two"}),
		"another cluster's CA":    secret("one-etcd", nil),
		"a restored token Secret": secret("two-sa", nil),
	} {
		if what != "a CA no spec restores" {
			MarkRestored(s, "two")
		}
		if what == "a restored token Secret" {
			s.Type, s.Annotations = corev1.SecretTypeServiceAccountToken, map[string]string{corev1.ServiceAccountNameKey: "default"}
		}
		refused(what, ui.Create(ctx, s))
	}
}

// TestIntegrationInterfaceCredentials holds the interface's account to the credentials it stores:
// it writes and deletes those, and no other Secret.
func TestIntegrationInterfaceCredentials(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ctx := context.Background()
	ui, err := client.New(interfaceAccount(cfg), client.Options{Scheme: admin.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	kubeconfig := &corev1.Secret{Namespace: interfaceNamespace, Name: "one-kubeconfig", Data: map[string][]byte{"value": []byte("apiVersion: v1\n")}}
	if err := admin.Create(ctx, kubeconfig); err != nil {
		t.Fatal(err)
	}
	waitForCredentialPolicy(t, ui, admin, interfaceNamespace)

	refused := func(what string, err error, message string) {
		t.Helper()
		if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), message) {
			t.Errorf("%s: %v, want refused for %q", what, err, message)
		}
	}

	for _, p := range CredentialPurposes() {
		values := map[string][]byte{}
		for _, k := range p.Keys {
			values[k] = []byte("value of " + k)
		}
		c := credential("one", p.Name, values)
		switch err := ui.Create(ctx, c); {
		case p.ApplianceOnly:
			refused("a cluster's "+p.Name+" credential", err, "not one for "+p.Name)
		case err != nil:
			t.Fatalf("storing one's %s credential: %v", p.Name, err)
		default:
			c.Data[p.Keys[0]] = []byte("replaced")
			if err := ui.Update(ctx, c); err != nil {
				t.Fatalf("replacing one's %s credential: %v", p.Name, err)
			}
			if err := ui.Delete(ctx, c); err != nil {
				t.Fatalf("removing one's %s credential: %v", p.Name, err)
			}
		}
		shared := credential("", p.Name, values)
		err := ui.Create(ctx, shared)
		switch {
		case p.Appliance && err != nil:
			t.Fatalf("storing the %s credential for every cluster: %v", p.Name, err)
		case p.Appliance:
			if deleted := ui.Delete(ctx, shared); deleted != nil {
				t.Fatalf("removing the %s credential for every cluster: %v", p.Name, deleted)
			}
		default:
			refused("a "+p.Name+" credential for every cluster", err, "not one for "+p.Name)
		}
	}

	targetKey := func(name, purpose string) *corev1.Secret {
		s := credential("", purpose, map[string][]byte{backupAccessKeyID: []byte("AKID")})
		s.Name, s.Labels[BackupTargetLabel] = name, "store"
		return s
	}
	key := targetKey(TargetKeySecretName("store"), "backup")
	if err := ui.Create(ctx, key); err != nil {
		t.Fatalf("storing a backup target's key: %v", err)
	}
	key.Data[backupAccessKeyID] = []byte("replaced")
	if err := ui.Update(ctx, key); err != nil {
		t.Fatalf("replacing a backup target's key: %v", err)
	}
	if err := ui.Delete(ctx, key); err != nil {
		t.Fatalf("removing a backup target's key: %v", err)
	}
	refused("a target's key under another name", ui.Create(ctx, targetKey("kubehenge-backup", "backup")), "kubehenge-backup-target-<target>")
	refused("a target's DNS-01 key", ui.Create(ctx, targetKey(TargetKeySecretName("store"), "dns01")), "not one for dns01")

	unlabelled := &corev1.Secret{Namespace: interfaceNamespace, Name: "one.backup", Type: CredentialType}
	refused("an unlabelled Secret", ui.Create(ctx, unlabelled), "not an unlabelled Secret")
	refused("an unknown purpose", ui.Create(ctx, credential("one", "ssh", nil)), "not one for ssh")
	named := credential("one", "backup", nil)
	named.Name = "one-kubeconfig2"
	refused("a credential under another name", ui.Create(ctx, named), "is named <cluster>.<purpose>")
	other := credential("two", "backup", nil)
	other.Name = "one.backup"
	refused("a credential under another cluster's name", ui.Create(ctx, other), "is named <cluster>.<purpose>")
	opaque := credential("one", "backup", nil)
	opaque.Type = corev1.SecretTypeOpaque
	refused("an Opaque credential", ui.Create(ctx, opaque), "of type kubehenge.dev/user-credential")
	token := credential("one", "backup", nil)
	token.Type = corev1.SecretTypeServiceAccountToken
	token.Annotations = map[string]string{corev1.ServiceAccountNameKey: "default"}
	refused("a ServiceAccount token", ui.Create(ctx, token), "of type kubehenge.dev/user-credential")
	held := credential("one", "backup", nil)
	held.Finalizers = []string{"kubehenge.dev/held"}
	refused("a credential with a finalizer", ui.Create(ctx, held), "carries no finalizers")

	taken := kubeconfig.DeepCopy()
	if err := admin.Get(ctx, client.ObjectKeyFromObject(taken), taken); err != nil {
		t.Fatal(err)
	}
	taken.Labels = map[string]string{CredentialLabel: "backup", CredentialClusterLabel: "one-kubeconfig"} //nolint:gosec // labels, not a credential
	taken.Data = map[string][]byte{"value": []byte("apiVersion: v1\nclusters: []\n")}
	refused("labelling a kubeconfig as a credential", ui.Update(ctx, taken), "changes no Secret but the credentials")
	refused("deleting a kubeconfig", ui.Delete(ctx, kubeconfig), "not an unlabelled Secret")

	elsewhere := credential("one", "backup", nil)
	elsewhere.Namespace = "team-a"
	// team-a is not among the interface's namespaces here.
	if err := ui.Create(ctx, elsewhere); !apierrors.IsForbidden(err) {
		t.Errorf("a credential outside the interface's namespace: %v, want forbidden", err)
	}

	// Anyone else, a GitOps tool or kubectl, is the policy's no concern.
	if err := admin.Delete(ctx, kubeconfig); err != nil {
		t.Errorf("the administrator deleting a kubeconfig: %v", err)
	}
}
