package ui

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func withTarget(t *testing.T, name string) *harness {
	t.Helper()
	h, _ := preflightHarness(t)
	dir := filepath.Join(h.server.Appliance.Dir, "management")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := `{"backupTargets":[{"name":"` + name + `","endpoint":"https://s3.example.invalid","bucket":"a"}]}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestAnAssistantAsksForATargetsKeyAndAPersonEntersIt(t *testing.T) {
	t.Parallel()
	h := withTarget(t, "offsite")
	a := askingOn(t, h, assist.Approval, assist.ActionCredential)
	q := a.ask(t, assist.ActionCredential, &assist.Args{Target: "offsite", Body: json.RawMessage(`{}`)})
	if q.State != assist.Waiting || !slices.Equal(q.Secrets, []string{"backup.accessKeyID", "backup.secretAccessKey"}) {
		t.Fatalf("%+v", q)
	}
	a.entered(t, q.ID, map[string]string{"backup.accessKeyID": "AKID-entered", "backup.secretAccessKey": "hushhush"})
	if secret, ok := storedSecret(t, h, provisioner.TargetKeySecretName("offsite")); !ok || string(secret.Data["secretAccessKey"]) != "hushhush" {
		t.Fatalf("stored %+v", secret)
	}
	q = a.ask(t, assist.ActionCredential, &assist.Args{Target: "offsite", Undo: true})
	if !strings.Contains(string(q.Preview), "key of backup target offsite") {
		t.Errorf("removing the key previews %s", q.Preview)
	}
}

func TestAnAssistantSetsUpManagementBackupsWithATargetsKey(t *testing.T) {
	t.Parallel()
	h, _ := onManagement(routeCall{})(t)
	h.server.Appliance.TargetKey = h.server.TargetKey
	a := askingOn(t, h, assist.Approval, "change_management_cluster")
	ask := func(useTarget string) assist.Request {
		return a.ask(t, "change_management_cluster", &assist.Args{
			Step: "backups", Body: json.RawMessage(`{"target":"minio","everyHours":6,"keep":3,"useTargetKey":` + useTarget + `}`),
		})
	}
	if q := ask("false"); !slices.Equal(q.Secrets, []string{cardPassphrase, "accessKeyID", "secretAccessKey"}) {
		t.Errorf("a key of their own asks for %v", q.Secrets)
	}
	expect(t, a.admin.do("PUT", "/api/backup-targets/minio/key", `{"values":{"accessKeyID":"TARGET","secretAccessKey":"secret"}}`), http.StatusOK)
	q := ask("true")
	if !slices.Equal(q.Secrets, []string{cardPassphrase}) || !strings.Contains(string(q.Preview), "key of the management cluster backups") {
		t.Fatalf("%v %s", q.Secrets, q.Preview)
	}
	a.entered(t, q.ID, passphrased)
	if !h.server.managementBackupsOf(t.Context()).FollowsTarget {
		t.Error("the backups do not take the target's key")
	}
}

func TestARemovedTargetsKeyGoesOnlyWithTheSettingsThatDropIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	h.clock = time.Now()
	b := h.browser()
	b.signIn("admin@pve")
	save := func(targets []appliance.BackupTarget) string {
		s := *a.SavedSettings()
		s.BackupTargets = targets
		expect(t, b.do("POST", "/api/setup", string(marshalled(t, map[string]any{"settings": s, "passphrase": statePassphrase}))), http.StatusAccepted)
		state := jobEnded(t, a).State
		h.server.finishing.Wait()
		return state
	}
	stored := func() bool {
		_, ok := storedSecret(t, h, provisioner.TargetKeySecretName("offsite"))
		return ok
	}
	save([]appliance.BackupTarget{{Name: "offsite", Endpoint: "https://s3.example.invalid", Bucket: "backups"}})
	expect(t, b.do("PUT", "/api/backup-targets/offsite/key", `{"values":{"accessKeyID":"AKID","secretAccessKey":"secret"}}`), http.StatusOK)
	config := filepath.Join(a.Dir, "management", "main.tf")
	if err := errors.Join(os.Remove(config), os.Mkdir(config, 0o700)); err != nil {
		t.Fatal(err)
	}
	if state := save(nil); state != "failed" || !stored() {
		t.Fatalf("after a %s run that kept the target in the settings, the key is stored: %v", state, stored())
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	a.Tofu = filepath.Join(t.TempDir(), "missing")
	if state := save(nil); state != "failed" || stored() {
		t.Errorf("after a %s run that saved the settings without the target, the key is stored: %v", state, stored())
	}
}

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
