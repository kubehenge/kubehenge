package ui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// exported is the spec of a cluster web with one typed credential, which is then deleted.
func exported(t *testing.T) (*asking, *appliance.Appliance, string) {
	t.Helper()
	h := newHarness(t)
	app, _, _ := managementWithTarget(t, h)
	a := askingOn(t, h, assist.Approval, createClusterAction, trustedAction)
	expect(t, a.admin.do("POST", "/api/clusters", createBody), http.StatusCreated)
	setUpBackups(t, a.admin)
	path := "/api/clusters/default/web/credentials/gitops"
	expect(t, a.admin.do("PUT", path, typedSecrets[path]), http.StatusOK)
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	rec := a.admin.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	cleanWeb(t, h, []string{"web.gitops"})
	return a, app, rec.Body.String()
}

func specBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAnAssistantsPlainSpecShowsTheCardOfACreateByHand(t *testing.T) {
	t.Parallel()
	a, _, spec := exported(t)
	cluster, _, _ := strings.Cut(spec, "\n---")
	renamed := strings.Replace(cluster, "\n  name: web\n", "\n  name: web2\n", 1)

	hand, err := a.create(t, strings.Replace(createBody, `"name":"web"`, `"name":"web2"`, 1))
	if err != nil {
		t.Fatal(err)
	}
	q, err := a.create(t, specBody(t, map[string]any{"spec": renamed}))
	if err != nil || q.State != assist.Waiting || !slices.Equal(q.Clusters, []string{"default/web2"}) {
		t.Fatalf("%+v %v", q, err)
	}
	var want, got preview
	if err = json.Unmarshal(hand.Preview, &want); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(q.Preview, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(want.Changes, got.Changes) || !slices.Equal(want.Touched, got.Touched) || !slices.Equal(hand.Secrets, q.Secrets) {
		t.Errorf("by hand %+v %v\nfrom the spec %+v %v", want, hand.Secrets, got, q.Secrets)
	}
	shown := a.server.viewRequest(&q).Input
	if slices.ContainsFunc(shown, func(i assist.Input) bool { return i.Field == "spec" }) ||
		!slices.Contains(shown, assist.Input{Field: "name", Value: "web2"}) {
		t.Errorf("the card lists %+v", shown)
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusOK)
	if err = a.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "web2"}, &clusterv1.Cluster{}); err != nil || a.state(t, q.ID) != assist.Done {
		t.Fatal(a.state(t, q.ID), err)
	}
}

func TestAnAssistantImportsASpecWithFewerBackups(t *testing.T) {
	t.Parallel()
	a, _, spec := exported(t)
	class := &clusterv1.ClusterClass{}
	if err := a.kube.Get(t.Context(), client.ObjectKey{Namespace: a.server.ClassNamespace, Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{Name: "backups", Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{
		Type: "object",
		Properties: map[string]clusterv1.JSONSchemaProps{
			"enabled": {Type: "boolean"}, "volumes": {Type: "string"},
			"retentionDays": {Type: "integer", Default: &apiextensionsv1.JSON{Raw: []byte("7")}},
		},
	}}})
	if err := a.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	cluster, _, _ := strings.Cut(spec, "\n---")
	fewer := strings.Replace(cluster, "\n    variables:\n",
		"\n    variables:\n    - name: backups\n      value:\n        enabled: true\n        retentionDays: 3\n        volumes: annotated\n", 1)
	q, err := a.create(t, specBody(t, map[string]any{"spec": fewer}))
	if err != nil || q.State != assist.Waiting {
		t.Fatalf("%+v %v", q, err)
	}
	var got preview
	if err = json.Unmarshal(q.Preview, &got); err != nil {
		t.Fatal(err)
	}
	shown := fmt.Sprintf("%+v", got.Changes)
	if !strings.Contains(shown, "backups.retentionDays") || !strings.Contains(shown, "annotated") {
		t.Errorf("the card shows %s", shown)
	}
}

func TestAnAssistantImportsASpecExportedDuringAnEtcdRestore(t *testing.T) {
	t.Parallel()
	a, _, spec := exported(t)
	cluster, _, _ := strings.Cut(spec, "\n---")
	during := strings.Replace(cluster, "\n  annotations:\n", "\n  annotations:\n"+
		"    "+provisioner.EtcdRestoreAnnotation+`: '{"snapshot":"web-1"}'`+"\n"+
		"    "+provisioner.EtcdRestoreStatusAnnotation+`: '{"snapshot":"web-1","paused":true}'`+"\n", 1)
	during = strings.Replace(during, "\nspec:\n", "\nspec:\n  paused: true\n  clusterNetwork:\n"+
		"    pods:\n      cidrBlocks: [10.244.0.0/16]\n    services:\n      cidrBlocks: [10.96.0.0/12]\n", 1)

	q, err := a.create(t, specBody(t, map[string]any{"spec": during}))
	if err != nil || q.State != assist.Waiting {
		t.Fatalf("%+v %v", q, err)
	}
	var got preview
	if err = json.Unmarshal(q.Preview, &got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []previewChange{
		{Name: "pod range", New: "10.244.0.0/16"},
		{Name: "service range", New: "10.96.0.0/12"},
	} {
		if !slices.Contains(got.Changes, want) {
			t.Errorf("the card shows %+v, without %+v", got.Changes, want)
		}
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusOK)
	made := &clusterv1.Cluster{}
	if err = a.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "web"}, made); err != nil {
		t.Fatal(a.state(t, q.ID), err)
	}
	if provisioner.RestoreInProgress(made) || made.Annotations[provisioner.EtcdRestoreStatusAnnotation] != "" || made.Spec.Paused != nil {
		t.Errorf("made with the restore's marks: %v %v", made.Annotations, made.Spec.Paused)
	}
}

func TestAPersonEntersTheOfflineKeyOfAnAssistantsSpecOnTheCard(t *testing.T) {
	t.Parallel()
	a, app, spec := exported(t)
	var log bytes.Buffer
	a.server.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))

	q, err := a.create(t, specBody(t, map[string]any{"spec": spec}))
	if err != nil || slices.Contains(q.Secrets, cardIdentity) || !strings.Contains(string(q.Preview), "web.gitops") {
		t.Fatalf("the appliance's own key opens it: %v %v %s", err, q.Secrets, q.Preview)
	}
	expect(t, a.admin.do("POST", "/api/assistants/requests/"+q.ID+"/refuse", `{}`), http.StatusOK)

	offline, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	sealed := sealedValue.ReplaceAllStringFunc(spec, func(line string) string {
		name, value, _ := strings.Cut(line, ": ")
		plain, openErr := app.OpenSpecSecret(value)
		if openErr != nil {
			t.Fatal(openErr)
		}
		var out bytes.Buffer
		w, sealErr := age.Encrypt(&out, offline.Recipient())
		if sealErr != nil {
			t.Fatal(sealErr)
		}
		_, _ = w.Write(plain)
		_ = w.Close()
		return name + ": " + base64.StdEncoding.EncodeToString(out.Bytes())
	})

	if _, err = a.create(t, specBody(t, map[string]any{"spec": sealed, "identity": offline.String()})); err == nil {
		t.Fatal("an assistant passed the offline key")
	}
	q, err = a.create(t, specBody(t, map[string]any{"spec": sealed}))
	if err != nil || !slices.Equal(q.Secrets, []string{cardIdentity}) {
		t.Fatalf("%+v %v", q, err)
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusConflict)
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"secrets":{"identity":"no key"}}`), http.StatusUnprocessableEntity)
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	wrong := a.admin.do("POST", approvePath(q.ID), specBody(t, map[string]any{"secrets": map[string]string{cardIdentity: other.String()}}))
	expect(t, wrong, http.StatusUnprocessableEntity)
	if !strings.Contains(wrong.Body.String(), "the offline key does not open Secret ") || a.state(t, q.ID) != assist.Waiting {
		t.Fatal(a.state(t, q.ID), wrong.Body)
	}
	rec := a.admin.do("POST", approvePath(q.ID), specBody(t, map[string]any{"secrets": map[string]string{cardIdentity: offline.String()}}))
	expect(t, rec, http.StatusOK)
	got := &corev1.Secret{}
	if err = a.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: provisioner.CredentialName("web", "gitops")}, got); err != nil ||
		string(got.Data["password"]) != "gitops-token-value" || a.state(t, q.ID) != assist.Done {
		t.Fatalf("%s: %v %v %s", a.state(t, q.ID), err, got.Data, rec.Body)
	}
	a.server.finishing.Wait()
	kept := log.String() + rec.Body.String()
	files := os.DirFS(a.dir)
	err = fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(files, path)
		kept += string(raw)
		return err
	})
	if err != nil || strings.Contains(kept, offline.String()) || strings.Contains(kept, "gitops-token-value") {
		t.Errorf("the key or a value is kept: %v", err)
	}
}

func TestAnAssistantsSpecThatCannotBeUsedIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	a, _, spec := exported(t)
	cluster, _, _ := strings.Cut(spec, "\n---")
	expect(t, a.admin.do("POST", "/api/clusters", strings.Replace(createBody, `"name":"web"`, `"name":"taken"`, 1)), http.StatusCreated)
	noValues := sealedValue.ReplaceAllString(spec, "other: x")
	for name, c := range map[string]struct{ spec, why string }{
		"a name that is taken":   {strings.Replace(cluster, "\n  name: web\n", "\n  name: taken\n", 1), "already exists"},
		"an unknown version":     {strings.Replace(cluster, "v1.36.5+rke2r1", "v1.2.3", 1), "Kubernetes version"},
		"broken YAML":            {"kind: [", "the file holds no Cluster"},
		"Secrets without values": {noValues, "Send withoutSecrets"},
	} {
		if _, err := a.create(t, specBody(t, map[string]any{"spec": c.spec})); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if list, err := a.server.grants.Requests(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("queued %v %v", list, err)
	}
}

func TestAnAssistantsSpecOpensAnotherClustersSecretsOnlyForWhoMayManageIt(t *testing.T) {
	t.Parallel()
	h, dev, store := webWithSecrets(t)
	h.server.storeSpecsOnce(t.Context(), map[string]string{})
	spec := strings.ReplaceAll(string(store.data[storedWebSpec]), "name: web", "name: evil")
	a := askingOn(t, h, assist.Approval, createClusterAction)
	g, _, err := h.server.grants.Add(t.Context(), &assist.NewGrant{ //nolint:gosec // the fake accounts' own
		Person: "dev@pve", Name: "laptop", Made: assist.ByKey, PVEToken: "dev@pve!assistant=secret",
		Switches: map[string]assist.State{createClusterAction: assist.Approval}, Ends: h.clock.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.grant = g
	body := specBody(t, map[string]any{"spec": spec})
	q, err := a.create(t, body)
	if err != nil || q.State != assist.Waiting {
		t.Fatalf("%+v %v", q, err)
	}

	h.accounts.grants["dev@pve"]["/pool/kubehenge"] = nil
	made := []string{"VM.Audit", "VM.Allocate"}
	h.accounts.viaPool = map[string]map[string][]string{"dev@pve": {"/pool/kubehenge": made, "/pool/kubehenge/default.evil": made}}
	const why = "takes the recovery key (--identity)"
	card := dev.do("GET", "/api/assistants/requests/"+q.ID, "")
	expect(t, card, http.StatusOK)
	var view requestView
	if err = json.Unmarshal(card.Body.Bytes(), &view); err != nil || !strings.Contains(view.CannotApprove, why) {
		t.Fatalf("the card says %q %v", view.CannotApprove, err)
	}
	rec := dev.do("POST", approvePath(q.ID), `{}`)
	expect(t, rec, http.StatusForbidden)
	if !strings.Contains(rec.Body.String(), why) || a.state(t, q.ID) != assist.Waiting {
		t.Fatal(a.state(t, q.ID), rec.Body)
	}
	other := specBody(t, map[string]any{"spec": strings.ReplaceAll(spec, "name: evil", "name: evil2")})
	h.accounts.viaPool["dev@pve"]["/pool/kubehenge/default.evil2"] = made
	if _, err = a.create(t, other); err == nil || !strings.Contains(err.Error(), why) {
		t.Errorf("an assistant of who may not manage web asked: %v", err)
	}
}

func TestANewClustersValuesReadPlainly(t *testing.T) {
	t.Parallel()
	a, _, spec := exported(t)
	cluster, _, _ := strings.Cut(spec, "\n---")
	ranged := strings.Replace(cluster, "\nspec:\n", "\nspec:\n  clusterNetwork:\n    pods:\n      cidrBlocks: [10.244.0.0/16]\n    services:\n      cidrBlocks: [10.96.0.0/12]\n", 1)
	q, err := a.create(t, specBody(t, map[string]any{"spec": strings.Replace(ranged, "\n  name: web\n", "\n  name: web3\n", 1)}))
	if err != nil {
		t.Fatal(err)
	}
	var got preview
	if err = json.Unmarshal(q.Preview, &got); err != nil {
		t.Fatal(err)
	}
	read := map[string]string{}
	for _, c := range got.Changes {
		read[c.Name] = c.New
		if strings.ContainsAny(c.New, `{["`) {
			t.Errorf("%s reads %s", c.Name, c.New)
		}
	}
	if read["pod range"] != "10.244.0.0/16" || read["service range"] != "10.96.0.0/12" || read["gateway"] == "" {
		t.Errorf("the card reads %+v", read)
	}
}

func TestASecretThatExistsIsKeptNotRestored(t *testing.T) {
	t.Parallel()
	a, _, spec := exported(t)
	name := provisioner.CredentialName("web", "gitops")
	if err := a.kube.Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}}); err != nil {
		t.Fatal(err)
	}
	q, err := a.create(t, specBody(t, map[string]any{"spec": spec}))
	if err != nil {
		t.Fatal(err)
	}
	var got preview
	if err = json.Unmarshal(q.Preview, &got); err != nil {
		t.Fatal(err)
	}
	restored := slices.ContainsFunc(got.Changes, func(c previewChange) bool {
		return c.Name == "restored Secrets" && strings.Contains(c.New, name)
	})
	if restored || !strings.Contains(string(q.Preview), `"kept":[{"kind":"Secret","name":"`+name+`"}]`) {
		t.Errorf("the card reads %s", q.Preview)
	}
}
