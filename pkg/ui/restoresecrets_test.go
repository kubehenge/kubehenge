package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func secretsRequest(t *testing.T, spec string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const (
	webRestorePath = "/api/clusters/default/web/secrets"
	storedWebSpec  = "clusters/default.web/cluster.yaml"
)

// webWithSecrets is the cluster web with a UID, the controller's Secrets and a typed credential, and
// backups set up.
func webWithSecrets(t *testing.T) (*harness, *browser, *countingStore) {
	t.Helper()
	h := newHarness(t)
	_, _, store := managementWithTarget(t, h)
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	setUpBackups(t, admin)
	setWebUID(t, h, "uid-1")
	const backup = "/api/clusters/default/web/credentials/backup"
	expect(t, admin.do("PUT", backup, typedSecrets[backup]), http.StatusOK)
	for name, value := range controllerSecrets {
		s := &corev1.Secret{Namespace: "default", Name: name, Data: controllerData(t, name, value)}
		if err := h.kube.Create(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	return h, dev, store
}

func setWebUID(t *testing.T, h *harness, uid types.UID) {
	t.Helper()
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	c.UID = uid
	if err := h.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func loseSecrets(t *testing.T, h *harness, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := h.kube.Delete(t.Context(), &corev1.Secret{Namespace: "default", Name: name}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheStoredSpecKeepsALostKeySecretUntilItIsRestored(t *testing.T) {
	t.Parallel()
	h, dev, store := webWithSecrets(t)
	ctx := t.Context()
	h.server.storeSpecsOnce(ctx, map[string]string{})
	loseSecrets(t, h, "web-backup-keys", "web.backup")
	emptied, err := readSecret(h, "web-encryption")
	if err != nil {
		t.Fatal(err)
	}
	emptied.Data = nil
	if err = h.kube.Update(ctx, emptied); err != nil {
		t.Fatal(err)
	}

	// The second look has no memory of the first, as after a restart.
	for range 2 {
		h.server.storeSpecsOnce(ctx, map[string]string{})
	}
	stored := string(store.data[storedWebSpec])
	if !strings.Contains(stored, "name: web-backup-keys\n") {
		t.Fatalf("the stored spec lost the Secret:\n%s", stored)
	}
	if !strings.Contains(stored, "name: web.backup\n") {
		t.Error("the stored spec dropped a credential lost by accident")
	}
	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("DELETE", "/api/clusters/default/web/credentials/backup", ""), http.StatusNoContent)
	h.server.storeSpecsOnce(ctx, map[string]string{})
	if strings.Contains(string(store.data[storedWebSpec]), "name: web.backup\n") {
		t.Error("the stored spec keeps a credential removed through the interface")
	}
	rec := dev.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	expect(t, dev.do("POST", webRestorePath, secretsRequest(t, rec.Body.String())), http.StatusOK)
	for _, name := range []string{"web-backup-keys", "web-encryption"} {
		got, err := readSecret(h, name)
		if err != nil {
			t.Fatal(err)
		}
		if string(got.Data["value"]) != controllerSecrets[name] {
			t.Errorf("restored %s as %v", name, got.Data)
		}
	}
}

func TestASealedSecretOpensUnderAnotherNameOnlyForWhoMayManageItsCluster(t *testing.T) {
	t.Parallel()
	for name, manages := range map[string]bool{"manages": true, "does not manage": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, dev, store := webWithSecrets(t)
			h.server.storeSpecsOnce(t.Context(), map[string]string{})
			spec := strings.ReplaceAll(string(store.data[storedWebSpec]), "name: web", "name: evil")
			if !manages {
				h.accounts.grants["dev@pve"]["/pool/kubehenge"] = nil
				made := []string{"VM.Audit", "VM.Allocate"}
				h.accounts.viaPool = map[string]map[string][]string{"dev@pve": {"/pool/kubehenge": made, "/pool/kubehenge/default.evil": made}}
			}

			rec := dev.do("POST", "/api/cluster-specs", specRequest(t, spec))
			expect(t, rec, http.StatusCreated)
			_, err := readSecret(h, "evil-backup-keys")
			if opened := err == nil; opened != manages {
				t.Errorf("opened = %v: %s", opened, rec.Body)
			}
			if !manages && !strings.Contains(rec.Body.String(), "takes the recovery key (--identity)") {
				t.Errorf("the answer does not say what opens it: %s", rec.Body)
			}
		})
	}
}

func TestTheDryRunNamesWhatCannotBeOpenedAndWhatFollows(t *testing.T) {
	t.Parallel()
	h, dev, store := webWithSecrets(t)
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	spec := sealedValue.ReplaceAllString(string(store.data[storedWebSpec]), provisioner.SealedSecretAnnotation+": AAAA")
	spec = strings.ReplaceAll(spec, "name: web", "name: again")

	rec := dev.do("POST", "/api/cluster-specs?dryRun=All", specRequest(t, spec))
	expect(t, rec, http.StatusOK)
	for _, want := range []string{"Secret default/again-backup-keys (", "older backups stay readable only with the old ones", "enter it again"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the dry run does not say %q: %s", want, rec.Body)
		}
	}
	err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "again"}, &clusterv1.Cluster{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("the dry run made the cluster: %v", err)
	}
}

func TestASpecOfAnEarlierClusterOfTheNameRestoresOnceConfirmed(t *testing.T) {
	t.Parallel()
	h, dev, store := webWithSecrets(t)
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	spec := string(store.data[storedWebSpec])
	loseSecrets(t, h, "web-backup-keys")
	setWebUID(t, h, "uid-2")

	asked := dev.do("POST", webRestorePath, secretsRequest(t, spec))
	expect(t, asked, http.StatusPreconditionFailed)
	for _, want := range []string{"earlier cluster default/web", "web-backup-keys", "what their keys encrypted", `"code":"earlierCluster"`} {
		if !strings.Contains(asked.Body.String(), want) {
			t.Errorf("the question does not say %q: %s", want, asked.Body)
		}
	}
	bare := strings.ReplaceAll(spec, provisioner.ClusterUIDAnnotation, "kubehenge.dev/other")
	expect(t, dev.do("POST", webRestorePath, secretsRequest(t, bare)), http.StatusPreconditionFailed)
	if _, err := readSecret(h, "web-backup-keys"); err == nil {
		t.Error("an earlier cluster's Secret was restored unconfirmed")
	}
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	if strings.Contains(string(store.data[storedWebSpec]), "name: web-backup-keys\n") {
		t.Error("the stored spec took over an earlier cluster's Secret")
	}
	raw, err := json.Marshal(map[string]any{"spec": spec, "earlier": true})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, dev.do("POST", webRestorePath, string(raw)), http.StatusOK)
	if _, err := readSecret(h, "web-backup-keys"); err != nil {
		t.Errorf("not restored once confirmed: %v", err)
	}
}

func TestRestoreNeedsOnlyTheRightToManageAndTakesAnOfflineKey(t *testing.T) {
	t.Parallel()
	h, _, store := webWithSecrets(t)
	offline, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	spec := sealedValue.ReplaceAllStringFunc(string(store.data[storedWebSpec]), func(string) string {
		var sealed bytes.Buffer
		w, sealErr := age.Encrypt(&sealed, offline.Recipient())
		if sealErr != nil {
			t.Fatal(sealErr)
		}
		_, _ = w.Write([]byte(`{"token":"dg=="}`))
		_ = w.Close()
		return provisioner.SealedSecretAnnotation + ": " + base64.StdEncoding.EncodeToString(sealed.Bytes())
	})
	loseSecrets(t, h, "web-gitops")
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	h.accounts.grants["viewer@pve"]["/pool/kubehenge/default.web"] = []string{"VM.Audit", "VM.Allocate"}
	var logged bytes.Buffer
	h.server.Log = slog.New(slog.NewTextHandler(&logged, nil))

	raw, err := json.Marshal(map[string]any{"spec": spec, "identity": "# offline\n" + offline.String() + "\n"})
	if err != nil {
		t.Fatal(err)
	}
	rec := viewer.do("POST", webRestorePath, string(raw))
	expect(t, rec, http.StatusOK)
	got, err := readSecret(h, "web-gitops")
	if err != nil || string(got.Data["token"]) != "v" {
		t.Errorf("restored %v, %v: %s", got, err, rec.Body)
	}
	if strings.Contains(logged.String(), offline.String()) {
		t.Error("the offline key was logged")
	}
}

func TestARefusedSecretDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	h, dev, store := webWithSecrets(t)
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	spec := string(store.data[storedWebSpec])
	loseSecrets(t, h, "web-backup-keys", "web-encryption", "web-gitops", "web.backup")
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the harness's client does not watch")
	}
	refused := map[string]bool{"web-backup-keys": true, "web-encryption": true}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if refused[obj.GetName()] {
				return errors.New("refused")
			}
			return c.Create(ctx, obj, opts...)
		},
	}))
	var logged bytes.Buffer
	h.server.Log = slog.New(slog.NewTextHandler(&logged, nil))

	rec := dev.do("POST", webRestorePath, secretsRequest(t, spec))
	expect(t, rec, http.StatusInternalServerError)
	for name := range refused {
		if !strings.Contains(rec.Body.String(), name) {
			t.Errorf("the answer does not name %s: %s", name, rec.Body)
		}
	}
	if _, err := readSecret(h, "web-gitops"); err != nil {
		t.Errorf("a Secret after the refused ones: %v", err)
	}
	if !strings.Contains(logged.String(), "restored cluster Secrets") || !strings.Contains(logged.String(), "web-gitops") {
		t.Errorf("the log does not name what was restored: %s", logged.String())
	}
	typed, err := readSecret(h, "web.backup")
	if err != nil {
		t.Fatal(err)
	}
	if len(typed.OwnerReferences) != 1 || typed.OwnerReferences[0].UID != "uid-1" || typed.OwnerReferences[0].Name != "web" {
		t.Errorf("the restored credential is owned by %v", typed.OwnerReferences)
	}

	logged.Reset()
	expect(t, dev.do("POST", webRestorePath, secretsRequest(t, spec)), http.StatusInternalServerError)
	if strings.Contains(logged.String(), "restored cluster Secrets") {
		t.Errorf("logged a restore that put nothing back: %s", logged.String())
	}
}

func TestOnlyTheMissingSpecSecretsOfAClusterAreRestored(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	managementWithTarget(t, h)
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	h.accounts.grants["viewer@pve"]["/pool/kubehenge/default.web"] = []string{"VM.Audit"}
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	setUpBackups(t, admin)
	ctx := t.Context()
	for name, value := range controllerSecrets {
		s := &corev1.Secret{Namespace: "default", Name: name, Data: controllerData(t, name, value)}
		if err := h.kube.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	h.server.storeSpecsOnce(ctx, map[string]string{})
	rec := dev.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	spec := rec.Body.String()
	const path = "/api/clusters/default/web/secrets"

	key := func(name string) client.ObjectKey { return client.ObjectKey{Namespace: "default", Name: name} }
	lost, kept := &corev1.Secret{}, &corev1.Secret{}
	if err := h.kube.Get(ctx, key("web-backup-keys"), lost); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.Delete(ctx, lost); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.Get(ctx, key("web-gitops"), kept); err != nil {
		t.Fatal(err)
	}
	kept.Data["value"] = []byte("changed-since")
	if err := h.kube.Update(ctx, kept); err != nil {
		t.Fatal(err)
	}
	before := &clusterv1.Cluster{}
	if err := h.kube.Get(ctx, key("web"), before); err != nil {
		t.Fatal(err)
	}

	expect(t, viewer.do("POST", path, secretsRequest(t, spec)), http.StatusForbidden)
	wrong := sealedValue.ReplaceAllString(spec, provisioner.SealedSecretAnnotation+": "+base64.StdEncoding.EncodeToString([]byte("another key's")))
	rec = dev.do("POST", path, secretsRequest(t, wrong))
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "Secret default/web-backup-keys (") {
		t.Errorf("the answer does not name it: %s", rec.Body)
	}
	if err := h.kube.Get(ctx, key("web-backup-keys"), &corev1.Secret{}); err == nil {
		t.Fatal("another key restored the Secret")
	}

	rec = dev.do("POST", path, secretsRequest(t, spec))
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "web-backup-keys") || strings.Contains(rec.Body.String(), "web-gitops") {
		t.Errorf("restored %s", rec.Body)
	}
	got := &corev1.Secret{}
	if err := h.kube.Get(ctx, key("web-backup-keys"), got); err != nil {
		t.Fatal(err)
	}
	if string(got.Data["value"]) != "backup-keys-value" {
		t.Errorf("restored %v", got.Data)
	}
	if err := h.kube.Get(ctx, key("web-gitops"), got); err != nil {
		t.Fatal(err)
	}
	if string(got.Data["value"]) != "changed-since" {
		t.Errorf("an existing Secret was replaced: %v", got.Data)
	}
	after := &clusterv1.Cluster{}
	if err := h.kube.Get(ctx, key("web"), after); err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion {
		t.Error("the Cluster was changed")
	}
}

func TestARebuiltClusterGetsItsLogOutputsCredentialsBack(t *testing.T) {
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
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{Name: "logs"})
	if err := h.kube.Update(ctx, class); err != nil {
		t.Fatal(err)
	}
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	logs, err := json.Marshal(map[string]any{"enabled": true, "outputs": []provisioner.LogOutput{
		{Name: "siem", Kind: "loki", Endpoint: "https://logs.example.com/loki/api/v1/push", Auth: "bearer"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: "logs", Value: apiextensionsv1.JSON{Raw: logs}})
	if err = h.kube.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	expect(t, admin.do("PUT", "/api/clusters/default/web/credentials/log-siem", `{"values":{"token":"log-token-value"}}`), http.StatusOK)
	h.server.storeSpecsOnce(ctx, map[string]string{})
	rec := dev.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	spec := rec.Body.String()

	cleanWeb(t, h, []string{"web.log-siem"})
	expect(t, dev.do("POST", "/api/cluster-specs", specRequest(t, spec)), http.StatusCreated)
	got := &corev1.Secret{}
	if err = h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: "web.log-siem"}, got); err != nil {
		t.Fatalf("the credential was not restored: %v", err)
	}
	if string(got.Data["token"]) != "log-token-value" || got.Type != provisioner.CredentialType {
		t.Errorf("restored %s %v", got.Type, got.Data)
	}
}

func TestAKeySecretIsFilledOnlyWhereItLacksAValue(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{Name: "web", Namespace: "default"}
	keys := func(password, ssec, etcd string) *corev1.Secret {
		return &corev1.Secret{Name: provisioner.BackupKeysSecretName(c.Name), Namespace: c.Namespace, Data: map[string][]byte{
			provisioner.BackupKeysKeyRepository: []byte(password), provisioner.BackupKeysKeySSEC: []byte(ssec), provisioner.BackupKeysKeyEtcd: []byte(etcd),
		}}
	}
	good, old := strings.Repeat("g", 32), strings.Repeat("o", 32)
	for _, tc := range []struct{ have, want *corev1.Secret }{
		{keys("password", "", "etcd"), keys("password", old, "etcd")},
		{keys("", good, "etcd"), keys("old-password", good, "etcd")},
		{keys("password", "short", "etcd"), keys("password", old, "etcd")},
	} {
		have := tc.have.DeepCopy()
		restore, skipped := restorable(c, []*corev1.Secret{keys("old-password", old, "old-etcd")}, map[string]*corev1.Secret{have.Name: have})
		if len(restore) != 1 || !maps.EqualFunc(restore[0].Data, tc.want.Data, bytes.Equal) {
			t.Errorf("%q restored as %v, %v", tc.have.Data, restore, skipped)
		}
	}
}

func TestARestoredCredentialIsNoLongerNotedAsRemoved(t *testing.T) {
	t.Parallel()
	h, dev, store := webWithSecrets(t)
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	spec := string(store.data[storedWebSpec])
	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("DELETE", "/api/clusters/default/web/credentials/backup", ""), http.StatusNoContent)

	expect(t, dev.do("POST", webRestorePath, secretsRequest(t, spec)), http.StatusOK)

	c := &clusterv1.Cluster{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	if noted := removedCredentials(c); len(noted) != 0 {
		t.Errorf("still noted as removed: %v", noted)
	}
}
