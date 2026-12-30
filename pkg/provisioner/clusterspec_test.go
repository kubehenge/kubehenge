package provisioner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestClusterSpecRoundTripsAndKeepsNoSecretValue(t *testing.T) {
	t.Parallel()
	c := cluster(variableOf("storage", `"local-lvm"`))
	c.ResourceVersion, c.UID = "42", "uid-1"
	c.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "x", "kubehenge.dev/created-by": "root@pam"}
	c.Status.Phase = "Provisioned"
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), clusterv1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{ClusterSpecClusterLabel: "web"}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Secret{Name: "web-token", Namespace: "team-a", Labels: labels, Data: map[string][]byte{"value": []byte("hunter2")}},
		&corev1.ConfigMap{Name: "web-settings", Namespace: "team-a", Labels: labels, Data: map[string]string{"a": "b"}},
		&corev1.ConfigMap{Name: "other", Namespace: "team-a"},
		&corev1.ConfigMap{Name: SpecSecretsConfigMap("web"), Namespace: "team-a", Data: map[string]string{specSecretsKey: "web-token"}},
	).Build()
	objects, err := ClusterSpecObjects(context.Background(), kube, c)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ClusterSpecYAML(c, objects, nil)
	if err != nil {
		t.Fatal(err)
	}
	if state, n := SpecSecretsState(raw); state != SpecSecretsOmitted || n != 1 {
		t.Errorf("a spec made without a sealer says %q, %d", state, n)
	}
	text := string(raw)
	for _, bad := range []string{"hunter2", "aHVudGVyMg", "  uid: uid-1", "last-applied", "Provisioned", "other"} {
		if strings.Contains(text, bad) {
			t.Errorf("the spec holds %q:\n%s", bad, text)
		}
	}
	for _, want := range []string{"kind: Cluster", "local-lvm", "web-settings", "kind: Secret", "created-by", ClusterUIDAnnotation + ": uid-1"} {
		if !strings.Contains(text, want) {
			t.Errorf("the spec lacks %q:\n%s", want, text)
		}
	}
	back, err := ParseClusterSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	if back.Name != "web" || back.Namespace != "team-a" || back.Spec.Topology.Version != c.Spec.Topology.Version || len(back.Spec.Topology.Variables) != 1 {
		t.Fatalf("read back %+v", back)
	}
	sum, _ := ClusterSpecSum(c, objects)
	if again, _ := ClusterSpecSum(c, objects); sum != again {
		t.Fatal("the same cluster gave different sums")
	}
	c.Spec.Topology.Version = "v1.37.2+rke2r1"
	if changed, _ := ClusterSpecSum(c, objects); sum == changed {
		t.Fatal("a changed cluster gave the same sum")
	}
	c.Spec.Topology.Version = cluster(variableOf("storage", `"local-lvm"`)).Spec.Topology.Version
	rotated, ok := objects[len(objects)-1].(*corev1.Secret)
	if !ok {
		t.Fatalf("the last object is %T", objects[len(objects)-1])
	}
	rotated.Data["value"] = []byte("rotated")
	if changed, _ := ClusterSpecSum(c, objects); sum == changed {
		t.Fatal("a rotated Secret value gave the same sum")
	}
}

func TestClusterSpecSealsSecretValuesAndLeavesNoneInPlainText(t *testing.T) {
	t.Parallel()
	c := cluster()
	labels := map[string]string{ClusterSpecClusterLabel: "web"}
	secret := &corev1.Secret{
		Name: "web-deploy-key", Namespace: "team-a", Labels: labels, Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"ssh-privatekey": []byte("hunter2")},
	}
	var plains [][]byte
	seal := func(plain []byte) (string, error) {
		plains = append(plains, plain)
		sum := sha256.Sum256(plain)
		return "sealed-" + hex.EncodeToString(sum[:]), nil
	}
	raw, err := ClusterSpecYAML(c, []client.Object{secret}, seal)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"hunter2", "aHVudGVyMg"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("the stored spec holds %q in plain text:\n%s", bad, raw)
		}
	}
	if string(secret.Data["ssh-privatekey"]) != "hunter2" {
		t.Error("sealing emptied the caller's Secret")
	}
	if state, n := SpecSecretsState(raw); state != SpecSecretsSealed || n != 1 {
		t.Errorf("state %q, %d", state, n)
	}
	if len(plains) != 1 || !strings.Contains(string(plains[0]), "ssh-privatekey") {
		t.Fatalf("the sealer was given %q", plains)
	}
	found, err := ParseSpecSecrets(raw)
	if err != nil || len(found) != 1 || found[0].Name != "web-deploy-key" || found[0].Namespace != "team-a" ||
		!strings.HasPrefix(found[0].Sealed, "sealed-") || found[0].Labels[ClusterSpecClusterLabel] != "web" {
		t.Fatalf("read back %+v, %v", found, err)
	}
}

func TestSealedValuesOpenForTheirOwnSecretOnly(t *testing.T) {
	t.Parallel()
	var sealed []byte
	_, err := ClusterSpecYAML(cluster(), []client.Object{
		&corev1.Secret{Name: "web-ca", Namespace: "team-a", Data: map[string][]byte{"k": []byte("v")}},
	}, func(plain []byte) (string, error) {
		sealed = plain
		return "sealed", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data, other, err := (&SpecSecret{Namespace: "team-a", Name: "web-ca"}).OpenedData("web", sealed)
	if err != nil || other != "" || string(data["k"]) != "v" {
		t.Errorf("its own Secret gives %v, %q, %v", data, other, err)
	}
	for _, s := range []SpecSecret{{Namespace: "team-a", Name: "other-ca"}, {Namespace: "team-b", Name: "web-ca"}} {
		if _, other, err := s.OpenedData("web", sealed); err != nil || other != "team-a/web" {
			t.Errorf("%s/%s: sealed for %q, %v", s.Namespace, s.Name, other, err)
		}
	}
	for _, old := range []string{"x", `[1]`} {
		if _, _, err := (&SpecSecret{Namespace: "team-a", Name: "web-ca"}).OpenedData("web", []byte(old)); err == nil || !strings.Contains(err.Error(), "Download the spec again") {
			t.Errorf("%s: %v", old, err)
		}
	}
}

func TestAnEmptiedKeySecretCountsAsLost(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), clusterv1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Secret{Name: "web-backup-keys", Namespace: "team-a", Data: map[string][]byte{"k": {}}},
		&corev1.Secret{Name: "web-ca", Namespace: "team-a"},
		&corev1.Secret{Name: "web-gitops", Namespace: "team-a"},
		&corev1.Secret{Name: "web-sa", Namespace: "team-a", Data: map[string][]byte{corev1.TLSCertKey: []byte("v"), corev1.TLSPrivateKeyKey: []byte("v")}},
	).Build()
	objects, err := ClusterSpecObjects(t.Context(), kube, cluster())
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 2 || objects[0].GetName() != "web-gitops" || objects[1].GetName() != "web-sa" {
		t.Errorf("the spec takes %v", objects)
	}
}

func TestClusterSpecObjectsFollowTheClusterAndNotALabel(t *testing.T) {
	t.Parallel()
	c := cluster()
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), clusterv1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	cert, key, err := newIngressCA("web", "web.example.com", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	secret := func(name string, labels map[string]string) *corev1.Secret {
		return &corev1.Secret{Name: name, Namespace: "team-a", Labels: labels, Data: map[string][]byte{
			BackupKeysKeyRepository: []byte("v"), BackupKeysKeySSEC: make([]byte, sseCKeyBytes), BackupKeysKeyEtcd: []byte("v"),
			encryptionConfigKey: []byte("v"), corev1.TLSCertKey: cert, corev1.TLSPrivateKeyKey: key,
		}}
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		secret("web-gitops", nil), secret("web-backup-keys", nil), secret("web-encryption", nil), secret("web.ingress-ca", nil),
		secret("web.backup", nil), secret("web.dns01", nil), secret("web.gitops", nil), secret("web.oidc-client", nil),
		secret("web-extra", map[string]string{ClusterSpecClusterLabel: "web"}),
		&corev1.ConfigMap{Name: SpecSecretsConfigMap("web"), Namespace: "team-a", Data: map[string]string{specSecretsKey: "web-extra"}},
		secret("web-kubeconfig", nil), secret("web-ca", nil), secret("web-sa", nil), secret("web-credentials", nil),
		secret("kubehenge-backup", nil), secret("kubehenge-webhook", nil), secret("other-gitops", nil),
	).Build()
	objects, err := ClusterSpecObjects(context.Background(), kube, c)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(objects))
	for _, o := range objects {
		got = append(got, o.GetName())
	}
	want := "web-backup-keys web-ca web-encryption web-extra web-gitops web-sa web.backup web.dns01 web.gitops web.ingress-ca web.oidc-client"
	if strings.Join(got, " ") != want {
		t.Errorf("collected\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
	for _, name := range []string{"web-gitops", "web-extra"} {
		if !SpecSecretBelongs(c, nil, &SpecSecret{Namespace: "team-a", Name: name, Labels: map[string]string{ClusterSpecClusterLabel: "web"}}) {
			t.Errorf("%s does not belong to its cluster", name)
		}
	}
	for _, s := range []SpecSecret{{Namespace: "team-a", Name: "other-gitops"}, {Namespace: "kube-system", Name: "web-gitops"}, {Namespace: "team-a", Name: "web-kubeconfig"}} {
		if SpecSecretBelongs(c, nil, &s) {
			t.Errorf("%s/%s was taken for the cluster's", s.Namespace, s.Name)
		}
	}
}

func TestALabelledSecretIsLeftOutOnlyWhereItsNameIsMadeOrInUse(t *testing.T) {
	t.Parallel()
	c := cluster()
	other := func(name string) clusterv1.Cluster { return clusterv1.Cluster{Name: name, Namespace: "team-a"} }
	clusters := []clusterv1.Cluster{*c, other("other"), other("web-peer")}
	labels := map[string]string{ClusterSpecClusterLabel: "web"}
	for name, want := range map[string]bool{
		"registry-login": true, "web-extra": true, "web-ca": true, "web.ingress-ca": true,
		"db-backups": true, "shop-ca": true, "shop.backup": true,
		"other-ca": false, "web-peer-ca": false, "other-backup-keys": false, "other.ingress-ca": false, "other.backup": false,
		"other.log-siem": false, "other-kubeconfig": false, "web.proxmox-token": false, "web-kubeconfig": false,
		"web-talosconfig": false, "web-credentials": false, "web-proxmox": false, "web-kube-vip": false,
		"web-audit-policy": false, "web-health": false, "web-nodes": false,
	} {
		if got := SpecSecretBelongs(c, clusters, &SpecSecret{Namespace: "team-a", Name: name, Labels: labels}); got != want {
			t.Errorf("%s belongs = %v, want %v", name, got, want)
		}
	}
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), clusterv1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	neighbour := other("other")
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&neighbour,
		&corev1.Secret{Name: "other-ca", Namespace: "team-a", Labels: labels},
		&corev1.ConfigMap{Name: SpecSecretsConfigMap("web"), Namespace: "team-a", Data: map[string]string{specSecretsKey: "other-ca"}},
	).Build()
	if objects, err := ClusterSpecObjects(t.Context(), kube, c); err != nil || len(objects) != 0 {
		t.Errorf("the spec takes %v, %v", objects, err)
	}
	spec, err := NoteLeftOut(t.Context(), kube, c, []byte("# Secrets: none\nkind: Cluster\n"))
	if err != nil || string(spec) != "# Secrets: none\n# Left out: other-ca\nkind: Cluster\n" {
		t.Errorf("noted %q, %v", spec, err)
	}
}

func TestASecretSealedByAReleasedVersionStillOpens(t *testing.T) {
	t.Parallel()
	s := &SpecSecret{Namespace: "team-a", Name: "web-ca"}
	data, _, err := s.OpenedData("web", []byte(`{"tls.key":"aw=="}`))
	if err != nil || string(data["tls.key"]) != "k" {
		t.Errorf("opened %v, %v", data, err)
	}
	if _, other, err := s.OpenedData("web", []byte(`{"for":"team-a/other-ca","data":{}}`)); err != nil || other != "team-a/other-ca" {
		t.Errorf("another Secret's values were sealed for %q, %v", other, err)
	}
}

func TestLostKeySecretsAreCarriedOverForTheSameClusterOnly(t *testing.T) {
	t.Parallel()
	c := cluster()
	c.UID = "uid-1"
	names := []string{"web-backup-keys", "web-ca", "web-gitops", "web-sa", "web.backup"}
	objects := make([]client.Object, 0, len(names))
	for _, name := range names {
		objects = append(objects, &corev1.Secret{Name: name, Namespace: "team-a", Labels: map[string]string{"of": name}, Data: map[string][]byte{"k": []byte(name)}})
	}
	objects = append(objects, &corev1.Secret{
		Name: "web-extra", Namespace: "team-a", Labels: map[string]string{ClusterSpecClusterLabel: "web"}, Data: map[string][]byte{"k": []byte("v")},
	})
	seal := func(plain []byte) (string, error) { return hex.EncodeToString(plain), nil }
	stored, err := ClusterSpecYAML(c, objects, seal)
	if err != nil {
		t.Fatal(err)
	}
	left := objects[3:4]
	lost := LostSpecSecrets(c, left, stored, time.Time{})
	if len(lost) != 5 || lost[0].Name != "web-backup-keys" || lost[1].Name != "web-ca" || lost[2].Name != "web-gitops" ||
		lost[3].Name != "web.backup" || lost[4].Name != "web-extra" {
		t.Fatalf("lost %+v", lost)
	}
	next, err := ClusterSpecYAML(c, left, seal, lost...)
	if err != nil {
		t.Fatal(err)
	}
	if state, n := SpecSecretsState(next); state != SpecSecretsSealed || n != 6 {
		t.Errorf("the next spec says %q, %d", state, n)
	}
	again := LostSpecSecrets(c, left, next, time.Time{})
	if len(again) != 5 || again[0].Sealed == "" || again[0].Sealed != lost[0].Sealed || again[0].Labels["of"] != "web-backup-keys" {
		t.Errorf("carried on as %+v", again)
	}
	unnamed, err := ClusterSpecYAML(cluster(), objects, seal)
	if err != nil {
		t.Fatal(err)
	}
	if got := LostSpecSecrets(c, left, unnamed, time.Time{}); len(got) != 0 {
		t.Errorf("a spec that names no cluster gave %+v", got)
	}
	made := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.CreationTimestamp = metav1.NewTime(made)
	bare := bytes.ReplaceAll(stored, []byte(ClusterUIDAnnotation), []byte("kubehenge.dev/other"))
	if got := LostSpecSecrets(c, left, bare, made.Add(time.Hour)); len(got) != 5 {
		t.Errorf("a spec stored for the cluster without a UID gave %+v", got)
	}
	if got := LostSpecSecrets(c, left, bare, made.Add(-time.Hour)); len(got) != 0 {
		t.Errorf("a spec stored before the cluster gave %+v", got)
	}
	c.Annotations = map[string]string{RemovedCredentialsAnnotation: "web.backup"}
	if got := LostSpecSecrets(c, left, stored, time.Time{}); len(got) != 4 {
		t.Errorf("a removed credential is kept: %+v", got)
	}
	c.UID = "uid-2"
	for name, raw := range map[string][]byte{"another cluster's": stored, "none": nil} {
		if got := LostSpecSecrets(c, left, raw, time.Time{}); len(got) != 0 {
			t.Errorf("%s spec gave %+v", name, got)
		}
	}
}

func TestAKeySecretIsIntactOnlyWithEveryValueItsTypeNeeds(t *testing.T) {
	t.Parallel()
	c := cluster()
	v := []byte("v")
	for _, tc := range []struct {
		name string
		data map[string][]byte
		want bool
	}{
		{"web-token", map[string][]byte{"other": v}, false},
		{"web-token", map[string][]byte{"value": v}, true},
		{"web-talos", map[string][]byte{"other": v}, false},
		{"web-talos", map[string][]byte{"certs": v}, true},
		{"web-ca", map[string][]byte{corev1.TLSCertKey: v, corev1.TLSPrivateKeyKey: {}}, false},
		{"web-ca", map[string][]byte{corev1.TLSCertKey: v, corev1.TLSPrivateKeyKey: v}, true},
	} {
		if got := KeyIntact(c, &corev1.Secret{Name: tc.name, Namespace: "team-a", Data: tc.data}); got != tc.want {
			t.Errorf("%s holding %v intact = %v, want %v", tc.name, tc.data, got, tc.want)
		}
	}
}

func TestClusterSpecKeepsTheCredentialsOfLogOutputs(t *testing.T) {
	t.Parallel()
	c := cluster()
	c.Spec.Topology.Variables = []clusterv1.ClusterVariable{{Name: "logs", Value: apiextensionsv1.JSON{Raw: []byte(`{"enabled":true,"outputs":[{"name":"siem"}]}`)}}}
	if !slices.Contains(ClusterSpecSecretNames(c), "web.log-siem") {
		t.Errorf("kept %v", ClusterSpecSecretNames(c))
	}
}

func TestParseClusterSpecRefusesWhatIsNoCluster(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "kind: ConfigMap\nmetadata:\n  name: a\n", "kind: Cluster\nspec: {}\n", "kind: Cluster\nmetadata:\n  name: a\nbogus: 1\n"} {
		if _, err := ParseClusterSpec([]byte(raw)); err == nil {
			t.Errorf("%q was taken for a cluster", raw)
		}
	}
}

func TestSpecSecretsRecordsTheLabelledSecretsOfEachCluster(t *testing.T) {
	t.Parallel()
	c := cluster()
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), clusterv1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	labelled := func(name, cluster string) *corev1.Secret {
		return &corev1.Secret{Name: name, Namespace: "team-a", Labels: map[string]string{ClusterSpecClusterLabel: cluster}}
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(c, labelled("web-b", "web"), labelled("web-a", "web"), labelled("other-a", "other")).Build()
	// The cache of the real manager does not hold ConfigMaps of a cluster's namespace, so the record
	// is read through the Reader and never the Client.
	noCache := interceptor.NewClient(kube, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*corev1.ConfigMap); ok {
			return errors.New("unable to get: " + key.String() + " because of unknown namespace for the cache")
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	record := &SpecSecrets{Client: noCache, Reader: kube}
	if err := record.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	names, err := SpecSecretNames(t.Context(), kube, c)
	if err != nil || strings.Join(names, " ") != "web-a web-b" {
		t.Fatalf("recorded %q, %v", names, err)
	}
	// A label taken off goes from the record, and a cluster with none keeps an empty one.
	if err = kube.Delete(t.Context(), labelled("web-a", "web")); err != nil {
		t.Fatal(err)
	}
	if err = kube.Delete(t.Context(), labelled("web-b", "web")); err != nil {
		t.Fatal(err)
	}
	if err = record.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if names, err = SpecSecretNames(t.Context(), kube, c); err != nil || len(names) != 0 {
		t.Fatalf("recorded %q after the Secrets went, %v", names, err)
	}
}

func TestClusterSpecWithoutSecretsSaysOnlyNone(t *testing.T) {
	t.Parallel()
	raw, err := ClusterSpecYAML(cluster(variableOf("storage", `"local-lvm"`)), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "# Secrets: none\n") {
		t.Errorf("the first line is %q", strings.SplitN(string(raw), "\n", 2)[0])
	}
	if state, n := SpecSecretsState(raw); state != SpecSecretsNone || n != 0 {
		t.Errorf("read back as %q, %d", state, n)
	}
}

func TestSpecSecretsNotesAChangedGitOpsCredentialOnItsCluster(t *testing.T) {
	t.Parallel()
	c := cluster()
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), clusterv1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	s := &corev1.Secret{Namespace: c.Namespace, Name: CredentialName(c.Name, gitOpsPurpose)}
	s.Labels = map[string]string{CredentialLabel: gitOpsPurpose, CredentialClusterLabel: c.Name}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(c, s).Build()
	record := &SpecSecrets{Client: kube, Reader: kube}
	if err := record.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	noted := func() string {
		got := &clusterv1.Cluster{}
		if err := kube.Get(t.Context(), client.ObjectKeyFromObject(c), got); err != nil {
			t.Fatal(err)
		}
		return got.Annotations[gitOpsCredentialAnnotation]
	}
	first := noted()
	if first == "" {
		t.Fatal("the credential was not noted on its cluster")
	}
	s.Data = map[string][]byte{"token": []byte("rotated")}
	if err := kube.Update(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if err := record.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if noted() == first {
		t.Error("a rotated credential left its cluster's note as it was")
	}
}
