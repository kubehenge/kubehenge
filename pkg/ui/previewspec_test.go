package ui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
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
	a := askingOn(t, h, assist.Approval, createClusterAction)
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
	rec := a.admin.do("POST", approvePath(q.ID), specBody(t, map[string]any{"secrets": map[string]string{cardIdentity: offline.String()}}))
	expect(t, rec, http.StatusOK)
	got := &corev1.Secret{}
	if err = a.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: provisioner.CredentialName("web", "gitops")}, got); err != nil ||
		string(got.Data["password"]) != "gitops-token-value" || a.state(t, q.ID) != assist.Done {
		t.Fatalf("%s: %v %v %s", a.state(t, q.ID), err, got.Data, rec.Body)
	}
	a.server.finishing.Wait()
	kept := log.String() + rec.Body.String()
	err = filepath.WalkDir(a.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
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
