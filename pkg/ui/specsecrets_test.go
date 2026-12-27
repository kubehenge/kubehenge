package ui

import (
	"bytes"
	"cmp"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

var sealedValue = regexp.MustCompile(provisioner.SealedSecretAnnotation + `: (\S+)`)

// typedSecrets are the credentials a user types into the interface for the cluster web. Their
// values must reach the spec sealed and come back with the cluster.
var typedSecrets = map[string]string{ //nolint:gosec // fixed test values
	"/api/clusters/default/web/credentials/backup":      `{"values":{"accessKeyID":"AKIA-web","secretAccessKey":"backup-secret-value"}}`,
	"/api/clusters/default/web/credentials/gitops":      `{"values":{"username":"deploy","password":"gitops-token-value"}}`,
	"/api/clusters/default/web/credentials/oidc-client": `{"values":{"clientSecret":"oidc-secret-value"}}`,
}

// controllerSecrets are what the controller makes beside a cluster and a rebuilt one cannot do
// without, and the Secrets it makes again, which a spec must leave out.
var (
	controllerSecrets = map[string]string{
		"web-gitops": "deploy-key-value", "web-backup-keys": "backup-keys-value",
		"web-encryption": "etcd-encryption-key-value", "web.ingress-ca": "ingress-ca-key-value",
	}
	regenerated = map[string]string{ //nolint:gosec // fixed test values
		"web-kubeconfig": "kubeconfig-value", "web-credentials": "pve-token-value",
	}
)

// controllerData is a controller's Secret holding value, as the controller can read it.
func controllerData(t *testing.T, name, value string) map[string][]byte {
	t.Helper()
	data := map[string][]byte{"value": []byte(value)}
	switch name {
	case "web-backup-keys":
		data[provisioner.BackupKeysKeyRepository], data[provisioner.BackupKeysKeyEtcd] = []byte(value), []byte(value)
		data[provisioner.BackupKeysKeySSEC] = make([]byte, 32)
	case "web-encryption":
		data["encryption-config.yaml"] = []byte(value)
	case "web.ingress-ca":
		cert := httptest.NewTLSServer(nil)
		defer cert.Close()
		key, err := x509.MarshalPKCS8PrivateKey(cert.TLS.Certificates[0].PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		data[corev1.TLSCertKey] = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.TLS.Certificates[0].Certificate[0]})
		data[corev1.TLSPrivateKeyKey] = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	}
	return data
}

func cleanWeb(t *testing.T, h *harness, names []string) {
	t.Helper()
	ctx := t.Context()
	if err := h.kube.Delete(ctx, &clusterv1.Cluster{Namespace: "default", Name: "web"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := h.kube.Delete(ctx, &corev1.Secret{Namespace: "default", Name: name}); err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
	}
}

func specRequest(t *testing.T, spec string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// providerSecrets are the Secrets each distribution's providers keep beside a Cluster, by their
// pinned sources, with the type and labels Cluster API gives them.
var providerSecrets = map[string][]string{
	"kubeadm": {"ca", "etcd", "proxy", "sa"},
	"rke2":    {"ca", "cca", "peer-etcd", "etcd", "token"},
	"k3s":     {"ca", "cca", "etcd", "token"},
	"talos":   {"talos", "ca"},
}

func TestRebuiltClusterGetsTheProvidersSecretsBackForEveryDistribution(t *testing.T) {
	t.Parallel()
	for distribution, suffixes := range providerSecrets {
		t.Run(distribution, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			managementWithTarget(t, h)
			admin := h.browser()
			admin.signIn("admin@pve")
			dev := h.browser()
			dev.signIn("dev@pve")
			expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
			setUpBackups(t, admin)
			ctx := t.Context()
			original := map[string]*corev1.Secret{}
			names := make([]string, 0, len(suffixes))
			for _, suffix := range suffixes {
				name := "web-" + suffix
				s := &corev1.Secret{
					Namespace: "default", Name: name, Type: "cluster.x-k8s.io/secret",
					Labels: map[string]string{"cluster.x-k8s.io/cluster-name": "web"},
					Data:   map[string][]byte{"tls.crt": []byte(distribution + "-crt-" + suffix), "tls.key": []byte(distribution + "-key-" + suffix)},
				}
				switch suffix {
				case "token":
					s.Data = map[string][]byte{"value": []byte(distribution + "-token")}
				case "talos":
					s.Data = map[string][]byte{"bundle": []byte(distribution + "-bundle")}
				}
				if err := h.kube.Create(ctx, s.DeepCopy()); err != nil {
					t.Fatal(err)
				}
				original[name] = s
				names = append(names, name)
			}
			h.server.storeSpecsOnce(ctx, map[string]string{})
			rec := dev.do("GET", "/api/clusters/default/web/spec", "")
			expect(t, rec, http.StatusOK)
			spec := rec.Body.String()
			for _, s := range original {
				secret := cmp.Or(string(s.Data["tls.key"]), string(s.Data["value"]), string(s.Data["bundle"]))
				if strings.Contains(spec, secret) || strings.Contains(spec, base64.StdEncoding.EncodeToString([]byte(secret))) {
					t.Fatalf("the spec holds %s in plain text", s.Name)
				}
			}

			cleanWeb(t, h, names)
			expect(t, dev.do("POST", "/api/cluster-specs", specRequest(t, spec)), http.StatusCreated)
			for name, want := range original {
				got := &corev1.Secret{}
				if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, got); err != nil {
					t.Errorf("%s was not restored: %v", name, err)
					continue
				}
				if !maps.EqualFunc(got.Data, want.Data, bytes.Equal) || got.Type != want.Type || got.Labels["cluster.x-k8s.io/cluster-name"] != "web" {
					t.Errorf("%s differs from the original: %v, %q, %v", name, got.Data, got.Type, got.Labels)
				}
			}
		})
	}
}

func TestSpecSecretsOpenOfflineWithAnExtraRecipientsKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a, _, store := managementWithTarget(t, h)
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	ctx := t.Context()
	offline, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	put := func(recipients ...string) *httptest.ResponseRecorder {
		raw, mErr := json.Marshal(map[string]any{
			"target": "minio", "everyHours": 6, "keep": 3, "accessKeyID": "AKID", "secretAccessKey": "secret",
			"passphrase": statePassphrase, "specRecipients": recipients,
		})
		if mErr != nil {
			t.Fatal(mErr)
		}
		return admin.do("PUT", "/api/appliance/etcd-backups", string(raw))
	}
	for _, bad := range []string{"age1nonsense", offline.String(), ""} {
		expect(t, put(bad), http.StatusUnprocessableEntity)
	}
	expect(t, put(offline.Recipient().String(), offline.Recipient().String()), http.StatusUnprocessableEntity)
	expect(t, put(offline.Recipient().String()), http.StatusOK)
	if got := a.SpecRecipients(); len(got) != 1 || got[0] != offline.Recipient().String() {
		t.Fatalf("recipients %v", got)
	}
	expect(t, admin.do("PUT", "/api/clusters/default/web/credentials/gitops", typedSecrets["/api/clusters/default/web/credentials/gitops"]), http.StatusOK)

	stored := map[string]string{}
	h.server.storeSpecsOnce(ctx, stored)
	spec := string(store.data["clusters/default.web/cluster.yaml"])
	secrets, err := provisioner.ParseSpecSecrets([]byte(spec))
	if err != nil || len(secrets) == 0 {
		t.Fatalf("the stored spec holds no Secrets: %v\n%s", err, spec)
	}
	opened := make([]map[string]any, 0, len(secrets))
	for i := range secrets {
		plain, openErr := appliance.OpenSealedSecret(secrets[i].Sealed, offline)
		if openErr != nil {
			t.Fatalf("the offline key does not open %s: %v", secrets[i].Name, openErr)
		}
		data, _, openErr := secrets[i].OpenedData("web", plain)
		if openErr != nil {
			t.Fatal(openErr)
		}
		opened = append(opened, map[string]any{"namespace": secrets[i].Namespace, "name": secrets[i].Name, "data": data})
	}

	// Another recipient rewrites the spec, though no value changed.
	second, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	expect(t, put(offline.Recipient().String(), second.Recipient().String()), http.StatusOK)
	h.server.storeSpecsOnce(ctx, stored)
	again, err := provisioner.ParseSpecSecrets(store.data["clusters/default.web/cluster.yaml"])
	if err != nil {
		t.Fatal(err)
	}
	for i := range again {
		if _, err = appliance.OpenSealedSecret(again[i].Sealed, second); err != nil {
			t.Errorf("the added recipient does not open %s: %v", again[i].Name, err)
		}
	}

	// The appliance lost its key, and the client opens the Secrets with the key it keeps.
	if err = os.Remove(filepath.Join(a.Dir, "etcd-backup", "spec-recovery.key")); err != nil {
		t.Fatal(err)
	}
	cleanWeb(t, h, []string{"web.gitops"})
	body, err := json.Marshal(map[string]any{"spec": spec, "opened": opened})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, dev.do("POST", "/api/cluster-specs", string(body)), http.StatusCreated)
	got := &corev1.Secret{}
	if err = h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: "web.gitops"}, got); err != nil {
		t.Fatalf("the Secret was not restored: %v", err)
	}
	if string(got.Data["password"]) != "gitops-token-value" {
		t.Errorf("restored %v", got.Data)
	}
}

// checkRestored asserts that every wanted Secret came back with its value, that a typed credential
// kept its type, labels and annotations, and that the Secrets the controller makes again did not.
func checkRestored(t *testing.T, h *harness, want map[string]string) {
	t.Helper()
	ctx := t.Context()
	for name, value := range want {
		got := &corev1.Secret{}
		if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, got); err != nil {
			t.Errorf("Secret %s was not restored: %v", name, err)
			continue
		}
		found := false
		for _, v := range got.Data {
			found = found || string(v) == value
		}
		if !found {
			t.Errorf("Secret %s holds %v", name, got.Data)
		}
	}
	typed := &corev1.Secret{}
	if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: "web.backup"}, typed); err != nil {
		t.Fatal(err)
	}
	if typed.Type != provisioner.CredentialType || typed.Labels[provisioner.CredentialClusterLabel] != "web" || typed.Annotations[provisioner.CredentialSetBy] != "admin@pve" {
		t.Errorf("the restored credential lost its type, labels or annotations: %+v", typed.ObjectMeta)
	}
	if typed.Labels[provisioner.CreateRequestKey] == "" {
		t.Error("the restored credential lacks the mark that has its Cluster own it")
	}
	for name := range regenerated {
		if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, &corev1.Secret{}); err == nil {
			t.Errorf("Secret %s, which the controller makes again, was restored", name)
		}
	}
}

func TestSpecSecretsAreSealedStoredAndRestoredWithTheCluster(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a, _, store := managementWithTarget(t, h)
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	ctx := t.Context()
	setUpBackups(t, admin)
	names := make([]string, 0, len(typedSecrets)+len(controllerSecrets)+len(regenerated))
	for path, body := range typedSecrets {
		expect(t, admin.do("PUT", path, body), http.StatusOK)
		names = append(names, "web."+path[strings.LastIndex(path, "/")+1:])
	}
	for _, group := range []map[string]string{controllerSecrets, regenerated} {
		for name, value := range group {
			if err := h.kube.Create(ctx, &corev1.Secret{Namespace: "default", Name: name, Data: controllerData(t, name, value)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name := range controllerSecrets {
		names = append(names, name)
	}
	for name := range regenerated {
		names = append(names, name)
	}
	h.server.storeSpecsOnce(ctx, map[string]string{})

	stored := string(store.data["clusters/default.web/cluster.yaml"])
	plainValues := []string{
		"backup-secret-value", "gitops-token-value", "oidc-secret-value", "AKIA-web", "deploy-key-value",
		"backup-keys-value", "etcd-encryption-key-value", "ingress-ca-key-value",
	}
	for _, value := range plainValues {
		if strings.Contains(stored, value) || strings.Contains(stored, base64.StdEncoding.EncodeToString([]byte(value))) {
			t.Fatalf("the backup target holds %q in plain text:\n%s", value, stored)
		}
	}
	if !strings.HasPrefix(stored, "# Secrets: sealed, 7\n") || len(sealedValue.FindAllString(stored, -1)) != 7 {
		t.Fatalf("the stored spec does not hold seven sealed Secrets:\n%s", stored)
	}
	for name := range regenerated {
		if strings.Contains(stored, "name: "+name+"\n") {
			t.Errorf("the spec holds %s, which the controller makes again", name)
		}
	}
	rec := dev.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	spec := rec.Body.String()
	if !strings.HasPrefix(spec, "# Secrets: sealed, 7\n") {
		t.Fatalf("the download: %s", spec)
	}

	// The same appliance, and so its key, restores every Secret with the cluster.
	cleanWeb(t, h, names)
	expect(t, dev.do("POST", "/api/cluster-specs", specRequest(t, spec)), http.StatusCreated)
	want := map[string]string{
		"web.backup": "backup-secret-value", "web.gitops": "gitops-token-value", "web.oidc-client": "oidc-secret-value",
		"web-gitops": "deploy-key-value", "web-backup-keys": "backup-keys-value",
		"web-encryption": "etcd-encryption-key-value", "web.ingress-ca": "ingress-ca-key-value",
	}
	checkRestored(t, h, want)

	// A Secret of another cluster in a spec is left out and named.
	cleanWeb(t, h, names)
	foreign := spec + "---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: other-gitops\n  namespace: default\n"
	rec = dev.do("POST", "/api/cluster-specs", specRequest(t, foreign))
	expect(t, rec, http.StatusCreated)
	if !strings.Contains(rec.Body.String(), "Secret default/other-gitops (does not belong to the cluster)") {
		t.Errorf("the answer does not name it: %s", rec.Body)
	}
	checkRestored(t, h, want)
	if _, err := readSecret(h, "other-gitops"); err == nil {
		t.Error("another cluster's Secret was made")
	}

	// Another appliance's key, and no key at all, create the cluster and name the Secrets.
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var sealed bytes.Buffer
	w, err := age.Encrypt(&sealed, other.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(`{}`))
	_ = w.Close()
	otherKey := sealedValue.ReplaceAllString(spec, provisioner.SealedSecretAnnotation+": "+base64.StdEncoding.EncodeToString(sealed.Bytes()))
	cleanWeb(t, h, names)
	rec = dev.do("POST", "/api/cluster-specs", specRequest(t, otherKey))
	expect(t, rec, http.StatusCreated)
	for name := range want {
		if !strings.Contains(rec.Body.String(), "Secret default/"+name+" ") {
			t.Errorf("the answer does not name %s: %s", name, rec.Body)
		}
	}
	if !strings.Contains(rec.Body.String(), "another recovery key") {
		t.Errorf("the answer does not say why: %s", rec.Body)
	}
	if err = os.Remove(filepath.Join(a.Dir, "etcd-backup", "spec-recovery.key")); err != nil {
		t.Fatal(err)
	}
	cleanWeb(t, h, names)
	rec = dev.do("POST", "/api/cluster-specs", specRequest(t, spec))
	expect(t, rec, http.StatusCreated)
	if !strings.Contains(rec.Body.String(), "Secret default/web-gitops") || !strings.Contains(rec.Body.String(), "no recovery key") {
		t.Errorf("a missing key is not named: %s", rec.Body)
	}
}
