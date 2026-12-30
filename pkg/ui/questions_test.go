package ui

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// question is what the call is answered with in place of a request.
func (a *asking) question(t *testing.T, action string, args *assist.Args, argument string) []string {
	t.Helper()
	q, err := a.server.AskChange(t.Context(), a.grant.ID, action, args, "")
	var asked *assist.Question
	if !errors.As(err, &asked) || asked.Argument != argument || q.ID != "" {
		t.Fatalf("asked %+v, got %+v %v", asked, q, err)
	}
	values := make([]string, 0, len(asked.Options))
	for _, o := range asked.Options {
		values = append(values, o.Value)
	}
	return values
}

func (a *asking) lossNow(t *testing.T) {
	t.Helper()
	if err := a.server.grants.SetLoss(t.Context(), a.grant.ID, assist.LossNow); err != nil {
		t.Fatal(err)
	}
}

func (a *asking) ask(t *testing.T, action string, args *assist.Args) assist.Request {
	t.Helper()
	q, err := a.server.AskChange(t.Context(), a.grant.ID, action, args, "")
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (a *asking) noBackup(t *testing.T) {
	t.Helper()
	if _, err := a.veleroBackups(t).Get(t.Context(), madeBackup, metav1.GetOptions{}); err == nil {
		t.Fatal("a backup was taken")
	}
}

func TestADeletionAsksAboutABackup(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	got := a.question(t, deleteClusterAction, a.args(), "answers."+assist.AnswerBackup)
	if !slices.Equal(got, []string{assist.BackupTakeFirst, "have_one", "none"}) {
		t.Fatal(got)
	}
	a.backupSettings(t, `{"enabled":false}`)
	got = a.question(t, deleteClusterAction, a.deleteArgs(assist.BackupTakeFirst), "answers."+assist.AnswerBackup)
	if !slices.Equal(got, []string{"have_one", "none"}) || a.deleted(t) {
		t.Fatal("an answer that no longer fits", got)
	}
}

func TestADeletionAtOnceWithoutABackupRunsAtOnce(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	a.lossNow(t)
	q := a.ask(t, deleteClusterAction, a.deleteArgs("none"))
	if q.State != assist.Done || !a.deleted(t) {
		t.Fatalf("%+v", q)
	}
	a.noBackup(t)
}

func TestADeletionAtOnceWaitsForItsBackup(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	a.lossNow(t)
	q := a.deletion(t)
	if q.State != assist.Delayed || q.Backup != madeBackup || a.deleted(t) {
		t.Fatalf("%+v", q)
	}
	a.restart(t)
	a.later(t, brakeEvery)
	if a.state(t, q.ID) != assist.Delayed || a.deleted(t) {
		got, _ := a.server.grants.Request(t.Context(), q.ID)
		t.Fatal(got.State, got.Held)
	}
	a.completeBackup(t)
	a.later(t, brakeEvery)
	if a.state(t, q.ID) != assist.Done || !a.deleted(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

func TestADeletionUnderAskMeFirstWaits(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	if err := a.server.grants.SetLoss(t.Context(), a.grant.ID, assist.LossAsk); err != nil {
		t.Fatal(err)
	}
	q := a.deletion(t)
	a.later(t, 50*time.Minute)
	if a.state(t, q.ID) != assist.Waiting || a.deleted(t) {
		t.Fatal(a.state(t, q.ID))
	}
	a.noBackup(t)
}

func TestAFailedBackupKeepsTheClusterAndAsksAgain(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	a.lossNow(t)
	q := a.deletion(t)
	backups := a.veleroBackups(t)
	o, err := backups.Get(t.Context(), madeBackup, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err = unstructured.SetNestedField(o.Object, "Failed", "status", "phase"); err != nil {
		t.Fatal(err)
	}
	o.SetResourceVersion("4")
	if _, err = backups.Update(t.Context(), o, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	a.later(t, brakeEvery)
	a.waits(t, q.ID, "ended as Failed")
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"confirm":"one","answers":{"backup":"none"}}`), http.StatusOK)
	if a.state(t, q.ID) != assist.Done || !a.deleted(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

// approved is a deletion approved and waiting for its backup.
func approved(t *testing.T) (*asking, assist.Request) {
	t.Helper()
	a := newAsking(t, assist.Approval, deleteClusterAction)
	q := a.deletion(t)
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"confirm":"one"}`), http.StatusOK)
	if a.state(t, q.ID) != assist.Waiting || a.deleted(t) {
		t.Fatal(a.state(t, q.ID))
	}
	return a, q
}

func TestAnApprovedDeletionTakesOneBackupAcrossARestart(t *testing.T) {
	t.Parallel()
	a, q := approved(t)
	a.restart(t)
	a.signedOut()
	a.completeBackup(t)
	a.later(t, brakeEvery)
	if a.state(t, q.ID) != assist.Done || !a.deleted(t) {
		got, err := a.server.grants.Request(t.Context(), q.ID)
		t.Fatal(got.State, got.Held, got.Outcome, err)
	}
}

func TestAnApprovalIsAskedAgainWhenTheTokenLacksTheRights(t *testing.T) {
	t.Parallel()
	a, q := approved(t)
	a.restart(t)
	a.signedOut()
	a.accounts.tokenGrants = map[string]map[string][]string{"admin@pve!assistant": {"/": {"VM.Audit"}}}
	a.completeBackup(t)
	a.later(t, brakeEvery)
	a.waits(t, q.ID, "approve again")
	if a.deleted(t) {
		t.Fatal("it ran without the rights")
	}
}

// signedOut forgets who approved, and every session, as an upgrade of the interface does.
func (a *asking) signedOut() {
	a.server.approvers.Clear()
	a.server.sessions.mu.Lock()
	defer a.server.sessions.mu.Unlock()
	clear(a.server.sessions.byID)
}

func TestAnApprovalGoesOnWithTheApproversSessionAfterARestart(t *testing.T) {
	t.Parallel()
	a, q := approved(t)
	a.restart(t)
	a.server.approvers.Clear()
	a.accounts.tokenGrants = map[string]map[string][]string{"admin@pve!assistant": {"/": {"VM.Audit"}}}
	a.completeBackup(t)
	a.later(t, brakeEvery)
	if a.state(t, q.ID) != assist.Done || !a.deleted(t) {
		got, err := a.server.grants.Request(t.Context(), q.ID)
		t.Fatal(got.State, got.Held, got.Outcome, err)
	}
}

func TestAnApprovedChangeFailsWhenItCannotBeRecorded(t *testing.T) {
	t.Parallel()
	a, q := approved(t)
	a.counter.fail = errors.New("the counter is unreachable")
	a.completeBackup(t)
	a.later(t, brakeEvery)
	if a.state(t, q.ID) != assist.Failed || a.deleted(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

func TestOnlySomeoneWithTheRightsApproves(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "restore_backup")
	args := a.args()
	args.Body = json.RawMessage(`{"backup":"shop-20261011","namespaces":["shop"],"volumeData":false}`)
	q := a.ask(t, "restore_backup", args)
	// VM.Allocate to see it, without the Sys.Modify a restore takes.
	delete(a.accounts.grants["dev@pve"], "/pool/kubehenge/default.one")
	dev := a.browser()
	dev.signIn("dev@pve")
	refused := dev.do("POST", approvePath(q.ID), `{}`)
	expect(t, refused, http.StatusForbidden)
	if !strings.Contains(refused.Body.String(), "needs Sys.Modify") || a.state(t, q.ID) != assist.Waiting {
		t.Fatal(a.state(t, q.ID), refused.Body)
	}
	for b, can := range map[*browser]bool{dev: false, a.admin: true} {
		read := b.do("GET", "/api/assistants/requests/"+q.ID, "")
		expect(t, read, http.StatusOK)
		if strings.Contains(read.Body.String(), `"cannotApprove"`) == can {
			t.Fatal(can, read.Body)
		}
	}
}

func TestARefusedChangeIsAskedForAgainOnlyOnTheirWord(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, deleteClusterAction)
	q := a.ask(t, deleteClusterAction, a.deleteArgs("none"))
	expect(t, a.admin.do("POST", "/api/assistants/requests/"+q.ID+"/refuse", `{}`), http.StatusOK)
	a.question(t, deleteClusterAction, a.deleteArgs("none"), "answers."+assist.AnswerAskedAgain)
	args := a.deleteArgs("none")
	args.Answers[assist.AnswerAskedAgain] = "yes"
	if again := a.ask(t, deleteClusterAction, args); again.ID == q.ID || again.State != assist.Waiting {
		t.Fatalf("%+v", again)
	}
}

func TestAWorkerPoolIsAskedFor(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "add_nodes")
	body := func(s string) *assist.Args {
		args := a.args()
		args.Body = json.RawMessage(s)
		return args
	}
	a.question(t, "add_nodes", body(`{}`), "count")
	if got := a.question(t, "add_nodes", body(`{"pool":"gone","count":4}`), "pool"); !slices.Equal(got, []string{"md-0"}) {
		t.Fatal(got)
	}
	a.question(t, "add_nodes", body(`{"workerPools":{"gone":4}}`), "pool")
	if q := a.ask(t, "add_nodes", body(`{"count":4}`)); q.State != assist.Waiting {
		t.Fatalf("%+v", q)
	}
}

func TestASwitchThatIsOffIsOfferedToChange(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Off, deleteClusterAction)
	a.question(t, deleteClusterAction, a.deleteArgs("none"), assist.ActionChangeAccess)
}

func access(t *testing.T, a *assist.Access) *assist.Args {
	t.Helper()
	return &assist.Args{Body: marshalled(t, a)}
}

func TestARightIsChangedOnAPersonsApproval(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed, "silence_alerts")
	right := &assist.Access{Right: &assist.Right{Name: deleteClusterAction, State: assist.Approval}}
	q := a.ask(t, assist.ActionChangeAccess, access(t, right))
	if q.State != assist.Waiting {
		t.Fatalf("%+v", q)
	}
	token := &browser{h: a.harness, token: "admin@pve!ci=secret"} //nolint:gosec // the fake accounts' own
	expect(t, token.do("POST", approvePath(q.ID), `{}`), http.StatusOK)
	if next := a.ask(t, deleteClusterAction, a.deleteArgs("none")); next.State != assist.Waiting {
		t.Fatalf("%+v", next)
	}
}

func TestANewAPITokenIsShownOnce(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed)
	q := a.ask(t, assist.ActionChangeAccess, access(t, &assist.Access{APIToken: &assist.TokenOrder{Create: "ci"}}))
	// Proxmox VE makes no token for a token.
	token := &browser{h: a.harness, token: "admin@pve!ci=secret"} //nolint:gosec // the fake accounts' own
	expect(t, token.do("POST", approvePath(q.ID), `{}`), http.StatusForbidden)
	rec := a.admin.do("POST", approvePath(q.ID), `{}`)
	expect(t, rec, http.StatusOK)
	var view requestView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	_, secret, found := strings.Cut(view.Once, "=")
	if view.State != assist.Done || !found || secret == "" {
		t.Fatalf("%+v", view)
	}
	if again := a.admin.do("GET", "/api/assistants/requests/"+q.ID, ""); strings.Contains(again.Body.String(), secret) {
		t.Fatal("the secret is answered twice")
	}
}

func TestSecretsAreEnteredOnTheCardAndNotKept(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed, "change_trusted_settings")
	c := a.cluster(t)
	class := &clusterv1.ClusterClass{}
	if err := a.kube.Get(t.Context(), client.ObjectKey{Namespace: a.server.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = []clusterv1.ClusterClassVariable{{Name: "backups", Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{
		Type:       "object",
		Properties: map[string]clusterv1.JSONSchemaProps{"enabled": {Type: "boolean"}, "target": {Type: "string"}},
	}}}}
	if err := a.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	args := a.args()
	args.Body = json.RawMessage(`{"variables":{"backups":{"enabled":true,"target":"s3://elsewhere.example/bucket"}}}`)
	q := a.ask(t, "change_trusted_settings", args)
	want := []string{"backup.accessKeyID", "backup.secretAccessKey"}
	if q.State != assist.Waiting || !slices.Equal(q.Secrets, want) {
		t.Fatalf("%+v", q)
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusConflict)
	rec := a.admin.do("POST", approvePath(q.ID), `{"secrets":{"backup.accessKeyID":"AKIA","backup.secretAccessKey":"hushhush"}}`)
	expect(t, rec, http.StatusOK)
	got, err := a.server.grants.Request(t.Context(), q.ID)
	if err != nil || got.State != assist.Done {
		t.Fatal(got.State, got.Outcome, got.Held, err)
	}
	stored, err := json.Marshal(got)
	if err != nil || strings.Contains(string(stored), "hushhush") || strings.Contains(rec.Body.String(), "hushhush") {
		t.Fatal("the secret is kept", err)
	}
}

func TestAChangedManagementProxyNamesTheClustersItReplaces(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "change_management_cluster")
	m := withManagementCluster(t, a.harness)
	requireStatePassphrase(t, m)
	settings := m.SavedSettings()
	settings.Proxy = &appliance.Proxy{URL: "http://192.0.2.3:3128"}
	q := a.ask(t, "change_management_cluster", &assist.Args{Body: marshalled(t, settings)})
	if !strings.Contains(string(q.Preview), "Replaces nodes of 1 cluster") {
		t.Fatalf("%s", q.Preview)
	}

	// The same address and user with no saved password: only a password typed on the card replaces.
	login := &appliance.Proxy{URL: "http://192.0.2.3:3128", User: "kubehenge"}
	p := &preview{}
	want := "A proxy password entered on approval replaces nodes of 1 cluster"
	if no := a.server.noteProxyRoll(t.Context(), p, login, login); no != nil || len(p.Warnings) != 1 || p.Warnings[0].Text != want {
		t.Fatal(no, p.Warnings)
	}
}

func TestTheManagementClustersSecretsAreTakenOnTheCard(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "change_management_cluster")
	m := withManagementCluster(t, a.harness)
	requireStatePassphrase(t, m)
	settings := m.SavedSettings()
	settings.DNSServers = []string{"192.0.2.2"}
	settings.Proxy = &appliance.Proxy{URL: "http://192.0.2.3:3128", User: "kubehenge"}
	args := &assist.Args{Body: marshalled(t, settings)}
	q := a.ask(t, "change_management_cluster", args)
	if !slices.Equal(q.Secrets, []string{cardPassphrase, cardProxyLogin}) {
		t.Fatalf("%+v", q)
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{}`), http.StatusConflict)
	rec := a.admin.do("POST", approvePath(q.ID), `{"secrets":{"passphrase":"`+statePassphrase+`","proxy.password":"hushhush"}}`)
	expect(t, rec, http.StatusOK)
	got, err := a.server.grants.Request(t.Context(), q.ID)
	stored, merr := json.Marshal(got)
	if err != nil || merr != nil || got.State != assist.Done || strings.Contains(string(stored), "hushhush") {
		t.Fatal(got.State, got.Outcome, got.Held, err, merr)
	}
	jobEnded(t, m)

	settings.Proxy.Password = "hushhush"
	_, err = a.server.AskChange(t.Context(), a.grant.ID, "change_management_cluster", &assist.Args{Body: marshalled(t, settings)}, "")
	if err == nil || err.Error() != errNeedsSecret.Error() {
		t.Fatal(err)
	}
}

func TestANewClustersBackupKeyIsTakenOnTheCard(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed, createClusterAction)
	class := &clusterv1.ClusterClass{}
	if err := a.kube.Get(t.Context(), client.ObjectKey{Namespace: a.server.ClassNamespace, Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{Name: "backups", Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{
		Type:       "object",
		Properties: map[string]clusterv1.JSONSchemaProps{"enabled": {Type: "boolean"}, "target": {Type: "string"}},
	}}})
	class.Annotations[provisioner.BackupTargetsAnnotation] = `[{"name":"offsite","url":"https://s3.example","bucket":"b","region":"r"}]`
	if err := a.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(createBody, `"variables":{`, `"variables":{"backups":{"enabled":true,"target":"offsite"},`, 1)
	q := a.ask(t, createClusterAction, &assist.Args{Body: json.RawMessage(body)})
	if !slices.Equal(q.Secrets, []string{"backup.accessKeyID", "backup.secretAccessKey"}) {
		t.Fatalf("%+v", q)
	}
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"secrets":{"backup.accessKeyID":"AKIA","backup.secretAccessKey":"hushhush"}}`), http.StatusOK)
	got, err := a.server.grants.Request(t.Context(), q.ID)
	if err != nil || got.State != assist.Done {
		t.Fatal(got.State, got.Outcome, got.Held, err)
	}
	key := &corev1.Secret{}
	name := client.ObjectKey{Namespace: "default", Name: provisioner.CredentialName("web", "backup")}
	if err := a.kube.Get(t.Context(), name, key); err != nil || string(key.Data["secretAccessKey"]) != "hushhush" {
		t.Fatal(err, key.Data)
	}
}

func TestANewClusterAsksEachTie(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, createClusterAction)
	without := func(parts ...string) *assist.Args {
		body := createBody
		for _, part := range parts {
			body = strings.Replace(body, part, "", 1)
		}
		return &assist.Args{Body: json.RawMessage(body)}
	}
	if got := a.question(t, createClusterAction, without(`"storage":"local-lvm",`), "variables.storage"); !slices.Equal(got, []string{"local-lvm", "tank"}) {
		t.Fatal(got)
	}
	if got := a.question(t, createClusterAction, without(`"bridge":"vmbr0",`), "variables.network.bridge"); len(got) < 2 {
		t.Fatal(got)
	}
	// The one distribution there is goes unasked.
	a.ask(t, createClusterAction, without(`"class":"kubehenge-rke2",`))

	class := &clusterv1.ClusterClass{}
	if err := a.kube.Get(t.Context(), client.ObjectKey{Namespace: a.server.ClassNamespace, Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	required := true
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{
		Name: "cni", Required: &required, Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{
			Type: "string", Enum: []apiextensionsv1.JSON{{Raw: []byte(`"cilium"`)}, {Raw: []byte(`"calico"`)}},
		}},
	})
	if err := a.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	if got := a.question(t, createClusterAction, without(), "variables.cni"); !slices.Equal(got, []string{"cilium", "calico"}) {
		t.Fatal(got)
	}

	talos := talosClass("v1.14.4", "v1.13.12")
	talos.Namespace = a.server.ClassNamespace
	if err := a.kube.Create(t.Context(), talos); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(createBody, `"kubehenge-rke2"`, `"kubehenge-talos"`, 1)
	body = strings.Replace(body, "v1.36.5+rke2r1", templates.TalosDefaultKubernetes, 1)
	got := a.question(t, createClusterAction, &assist.Args{Body: json.RawMessage(body)}, "variables."+provisioner.TalosVersionVariable)
	if !slices.Equal(got, []string{"v1.14.4", "v1.13.12"}) {
		t.Fatal(got)
	}
}
