package ui

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestOnlyAnAdministratorStoresATargetsKey(t *testing.T) {
	t.Parallel()
	h, admin := preflightHarness(t)
	dir := filepath.Join(h.server.Appliance.Dir, "management")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := `{"backupTargets":[{"name":"offsite","endpoint":"https://s3.example.invalid","bucket":"a"}]}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	const body = `{"values":{"accessKeyID":"AKID","secretAccessKey":"secret"}}`
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("PUT", "/api/backup-targets/offsite/key", body), http.StatusForbidden)
	expect(t, admin.do("PUT", "/api/backup-targets/elsewhere/key", body), http.StatusNotFound)
	expect(t, admin.do("PUT", "/api/backup-targets/offsite/key", body), http.StatusOK)
	secret, ok := storedSecret(t, h, provisioner.TargetKeySecretName("offsite"))
	if !ok || secret.Labels[provisioner.BackupTargetLabel] != "offsite" || string(secret.Data["accessKeyID"]) != "AKID" {
		t.Errorf("stored %+v", secret)
	}
	c := cluster("default", "one")
	c.Annotations = map[string]string{provisioner.TargetKeyHandedAnnotation: "stale"}
	setVariable(c, "backups", []byte(`{"enabled":true,"target":"offsite","sharedCredential":true}`))
	if err := h.kube.Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	states := h.server.targetKeyStates(t.Context())
	if got := states["offsite"]; !got.Set || !slices.Equal(got.Old, []string{"default/one"}) {
		t.Errorf("state after the key changed = %+v", got)
	}
	targets := []appliance.BackupTarget{{Name: "offsite"}}
	if problem := (setupKeys{"offsite": nil}).check(targets); problem != "" {
		t.Errorf("removing a key: %s", problem)
	}
	if (setupKeys{"elsewhere": nil}).check(targets) == "" || (setupKeys{"offsite": {"accessKeyID": "AKID"}}).check(targets) == "" {
		t.Error("a key for no target, or half a key, passed")
	}
	expect(t, admin.do("PUT", "/api/clusters/default/one/credentials/backup", body), http.StatusOK)
	if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(c), c); err != nil {
		t.Fatal(err)
	}
	if backupsOf(c).SharedCredential {
		t.Error("a cluster with a key of its own still takes the target's")
	}
}
