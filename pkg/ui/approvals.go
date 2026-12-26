package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// backupTimeout is how long a change waits for the backup it takes first.
const backupTimeout = 4 * time.Hour

// approval is who approved a request and the secrets they entered, kept in memory only.
type approval struct {
	u       user
	secrets map[string]string
}

// answersOf are the assistant's answers, with what the approver chose on the card over them.
func answersOf(q *assist.Request) map[string]string {
	var args assist.Args
	answers := map[string]string{}
	if json.Unmarshal(q.Args, &args) == nil {
		maps.Copy(answers, args.Answers)
	}
	maps.Copy(answers, q.Answers)
	return answers
}

// startBackup takes a backup of the cluster and names it, or says why there is none.
func (s *Server) startBackup(ctx context.Context, u user, c *clusterv1.Cluster) (string, string) {
	backUp, err := assist.ReplayOf("back_up_cluster", &assist.Args{Namespace: c.Namespace, Cluster: c.Name})
	if err != nil {
		return "", err.Error()
	}
	a, err := s.serve(ctx, u, &backUp, 0)
	if err != nil {
		return "", err.Error()
	}
	var made backupView
	if a.status != http.StatusCreated || json.Unmarshal(a.body.Bytes(), &made) != nil || made.Name == "" {
		return "", a.refusal()
	}
	return made.Name, ""
}

// backupState tells whether the backup is complete, and why it never will be.
func (s *Server) backupState(ctx context.Context, u user, c *clusterv1.Cluster, name string) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, veleroTimeout)
	defer cancel()
	v, why, err := s.velero(ctx, u, c, provisioner.IdentityBackups)
	switch {
	case err != nil:
		return false, err.Error()
	case v == nil:
		return false, why
	}
	o, err := v.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, "the backup cannot be read: " + err.Error()
	}
	switch phase := backupOf(o).Phase; phase {
	case veleroCompleted:
		return true, ""
	case "Failed", "PartiallyFailed", "FailedValidation", "Deleting":
		return false, "the backup ended as " + phase
	}
	if made := o.GetCreationTimestamp(); !made.IsZero() && s.now().Sub(made.Time) > backupTimeout {
		return false, "the backup did not finish in " + backupTimeout.String()
	}
	return false, ""
}

// backupGate is why the change waits for the backup it takes first, or nil once that is complete.
func (s *Server) backupGate(ctx context.Context, u user, q *assist.Request, rep *assist.Replay, approved bool) *assist.Later { //nolint:revive // whether a person approved is a fact of the run
	a := answersOf(q)
	if s.demo != nil || a[assist.AnswerBackup] != assist.BackupTakeFirst && a[assist.AnswerLastBackup] != assist.BackUpFirst {
		return nil
	}
	none := func(why string) *assist.Later { return &assist.Later{Why: "no backup: " + why, Backup: new(string)} }
	c := &clusterv1.Cluster{}
	if u.kube == nil || u.kube.Get(ctx, client.ObjectKey{Namespace: rep.Values["namespace"], Name: rep.Values["name"]}, c) != nil {
		return none("the cluster cannot be read")
	}
	if !backupsOf(c).Enabled {
		return none("the cluster has no backup target any more")
	}
	pending := &assist.Later{Why: "waiting for the backup", Keep: true}
	if q.Backup == "" {
		name, why := s.startBackup(ctx, u, c)
		if why != "" {
			return none(why)
		}
		pending.Backup = &name
		if !approved {
			pending.RunsAt = s.now()
		}
		return pending
	}
	switch complete, failed := s.backupState(ctx, u, c, q.Backup); {
	case complete:
		return nil
	case failed != "":
		return none(failed)
	}
	return pending
}

// secretFields are the settings that send a stored credential somewhere, and the credential's purpose.
var secretFields = []struct{ field, purpose string }{
	{"backups.", runBackup},
	{"etcdSnapshots.", runBackup},
	{"certificates.dns01.", "dns01"},
	{"certificates.acme.", "acme-eab"},
	{"gitops.", "gitops"},
	{"oidc.", "oidc-client"},
	{"loadBalancer.bgp.", "bgp"},
	{"monitoring.remoteWrite.", "remote-write"},
	{"monitoring.externalAlertmanagers", "external-alertmanager"},
	{"monitoring.alertReceivers", "alerts-email"},
}

// secretNames are what a person enters for a setting, as purpose.key.
func secretNames(field string) []string {
	var purpose string
	if rest, ok := strings.CutPrefix(field, "logs.outputs["); ok {
		name, _, _ := strings.Cut(rest, "]")
		purpose = provisioner.LogOutputPurposePrefix + name
	}
	for _, f := range secretFields {
		if strings.HasPrefix(field, f.field) {
			purpose = f.purpose
		}
	}
	p, known := provisioner.CredentialPurposeNamed(purpose)
	if !known {
		return []string{field}
	}
	keys := p.Keys
	if len(keys) == 0 {
		keys = p.Optional
	}
	names := make([]string, len(keys))
	for i, key := range keys {
		names[i] = p.Name + "." + key
	}
	return names
}

// credentialsOf sorts the entered secrets by purpose, or says what is wrong with them.
func credentialsOf(names []string, values map[string]string) (map[string]map[string]string, int, string) {
	for name := range values {
		if !slices.Contains(names, name) {
			return nil, http.StatusUnprocessableEntity, "this takes no secret " + name
		}
	}
	out := map[string]map[string]string{}
	for _, name := range names {
		purpose, key, _ := strings.Cut(name, ".")
		p, known := provisioner.CredentialPurposeNamed(purpose)
		if values[name] == "" {
			if !known || !slices.Contains(p.Optional, key) {
				return nil, http.StatusConflict, "enter " + name
			}
			continue
		}
		if out[purpose] == nil {
			out[purpose] = map[string]string{}
		}
		out[purpose][key] = values[name]
	}
	for purpose, given := range out {
		if p, known := provisioner.CredentialPurposeNamed(purpose); known {
			if _, problem := credentialValues(p, given); problem != "" {
				return nil, http.StatusUnprocessableEntity, problem
			}
		}
	}
	return out, 0, ""
}

// storeSecrets stores what the approver entered, through the interface's own routes, as them.
func (s *Server) storeSecrets(ctx context.Context, u user, q *assist.Request, rep *assist.Replay) error {
	var entered map[string]string
	if kept, ok := s.approvers.Load(q.ID); ok {
		if a, ok := kept.(approval); ok {
			entered = a.secrets
		}
	}
	credentials, _, problem := credentialsOf(q.Secrets, entered)
	if problem != "" {
		return errors.New(problem)
	}
	if s.demo != nil {
		return nil
	}
	for purpose, values := range credentials {
		path := "/api/clusters/" + url.PathEscape(rep.Values["namespace"]) + "/" + url.PathEscape(rep.Values["name"]) + "/credentials/" + purpose
		a, err := s.serve(ctx, u, &assist.Replay{Method: http.MethodGet, Path: path}, 0)
		if err != nil {
			return err
		}
		var was credentialView
		if a.status != http.StatusOK || json.Unmarshal(a.body.Bytes(), &was) != nil {
			return fmt.Errorf("reading the credential: %s", a.refusal())
		}
		body, err := json.Marshal(map[string]any{"values": values, "resourceVersion": was.ResourceVersion})
		if err != nil {
			return fmt.Errorf("writing the credential: %w", err)
		}
		if a, err = s.serve(ctx, u, &assist.Replay{Method: http.MethodPut, Path: path, Body: body}, 0); err != nil {
			return err
		}
		if a.status != http.StatusOK {
			return fmt.Errorf("storing the credential: %s", a.refusal())
		}
	}
	return nil
}

// cardChoices are the actions whose card offers the backup choice.
var cardChoices = []string{deleteClusterAction, actionRestoreBackup, actionRestoreEtcd}

// tick keeps what the approver chose on the card. It answers when it has refused.
func (s *Server) tick(w http.ResponseWriter, r *http.Request, u user, store *assist.Store, q *assist.Request, answers map[string]string) bool {
	for name, value := range answers {
		ok := name == assist.AnswerBackup && slices.Contains(cardChoices, q.Action) &&
			slices.Contains([]string{assist.BackupTakeFirst, "have_one", effectNone}, value)
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, "the card offers no "+name+" "+value)
			return false
		}
		if value == assist.BackupTakeFirst {
			approver, err := s.kubeUser(r.Context(), u)
			c := &clusterv1.Cluster{}
			ns, n, _ := strings.Cut(strings.Join(q.Clusters, ""), "/")
			if err != nil || approver.kube == nil || approver.kube.Get(r.Context(), client.ObjectKey{Namespace: ns, Name: n}, c) != nil || !backupsOf(c).Enabled {
				writeError(w, http.StatusConflict, "the cluster has no backup target. Set one on its Backups page")
				return false
			}
		}
		if _, err := closed(store.Answer(r.Context(), q.ID, name, value)); err != nil {
			s.requestError(w, r, err)
			return false
		}
	}
	return true
}

// approvesAccess refuses a change of access that the approver's sign-in cannot make, which leaves the
// request waiting. It answers when it has refused.
func (s *Server) approvesAccess(w http.ResponseWriter, r *http.Request, u user, q *assist.Request) bool {
	rep, err := replayOfRequest(q)
	if err != nil {
		return true // The run says so.
	}
	var body struct {
		Switches map[string]assist.State `json:"switches"`
		Loss     assist.Loss             `json:"loss"`
		ReadOnly *bool                   `json:"readOnly"`
		Name     string                  `json:"name"`
	}
	if readSettings(rep.Body, &body) != nil {
		return true
	}
	switch {
	case rep.Values["namespace"] != "":
		return body.ReadOnly == nil || *body.ReadOnly || inBrowser(w, u)
	case rep.Values["id"] != "":
		g, err := s.grants.Grant(r.Context(), rep.Values["id"])
		if err != nil {
			return true
		}
		_, raise, err := g.Split(body.Switches)
		loosens := body.Loss == assist.LossNow && g.Loss != assist.LossNow || body.Loss == assist.LossWait && g.Loss == assist.LossAsk
		if err != nil || len(raise) == 0 && !loosens {
			return true
		}
	}
	if q.Person != person(u) {
		writeError(w, http.StatusForbidden, "only "+q.Person+" approves this")
		return false
	}
	return inBrowser(w, u)
}
