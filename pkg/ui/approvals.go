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

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const backupTimeout = 4 * time.Hour

type approval struct {
	u       user
	secrets map[string]string
}

func answersOf(q *assist.Request) map[string]string {
	var args assist.Args
	answers := map[string]string{}
	if json.Unmarshal(q.Args, &args) == nil {
		maps.Copy(answers, args.Answers)
	}
	maps.Copy(answers, q.Answers)
	return answers
}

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
	case stateFailed, veleroPartiallyFailed, veleroInvalid, veleroDeleting:
		return false, "the backup ended as " + phase
	}
	if made := o.GetCreationTimestamp(); !made.IsZero() && s.now().Sub(made.Time) > backupTimeout {
		return false, "the backup did not finish in " + backupTimeout.String()
	}
	return false, ""
}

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

var secretFields = []struct{ field, purpose string }{
	{"backups.", runBackup},
	{"backups.secondTarget", secondBackupPurpose},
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

func mayStayEmpty(name string, keyLater bool) bool {
	return name == cardProxyLogin || strings.HasPrefix(name, secondBackupPurpose+".") || keyLater && strings.HasPrefix(name, "backup.")
}

func unfitSecrets(names []string, values map[string]string) string {
	for name := range values {
		if !slices.Contains(names, name) {
			return "this takes no secret " + name
		}
	}
	if key := values[cardIdentity]; key != "" {
		if _, err := appliance.ParseSpecIdentities(strings.NewReader(key)); err != nil {
			return notAnIdentity
		}
	}
	return ""
}

func credentialsOf(action string, names []string, values map[string]string) (map[string]map[string]string, int, string) {
	keyLater := action == createClusterAction && values["backup.accessKeyID"] == "" && values["backup.secretAccessKey"] == ""
	if problem := unfitSecrets(names, values); problem != "" {
		return nil, http.StatusUnprocessableEntity, problem
	}
	out := map[string]map[string]string{}
	for _, name := range names {
		purpose, key, _ := strings.Cut(name, ".")
		p, known := provisioner.CredentialPurposeNamed(purpose)
		if values[name] == "" {
			if !mayStayEmpty(name, keyLater) && (!known || !slices.Contains(p.Optional, key)) {
				return nil, http.StatusConflict, "enter " + name
			}
			continue
		}
		if out[purpose] == nil {
			out[purpose] = map[string]string{}
		}
		out[purpose][key] = values[name]
	}
	if problem := refusedCredentials(out); problem != "" {
		return nil, http.StatusUnprocessableEntity, problem
	}
	return out, 0, ""
}

func refusedCredentials(entered map[string]map[string]string) string {
	for purpose, given := range entered {
		if p, known := provisioner.CredentialPurposeNamed(purpose); known {
			if _, problem := credentialValues(p, given); problem != "" {
				return problem
			}
		}
	}
	return ""
}

func (s *Server) storeSecrets(ctx context.Context, u user, q *assist.Request, rep *assist.Replay) error {
	var entered map[string]string
	if kept, ok := s.approvers.Load(q.ID); ok {
		if a, ok := kept.(approval); ok {
			entered = a.secrets
		}
	}
	credentials, _, problem := credentialsOf(q.Action, q.Secrets, entered)
	if problem != "" {
		return errors.New(problem)
	}
	if s.demo != nil {
		return nil
	}
	if inChange, err := enterSecrets(rep, entered, credentials); inChange || err != nil {
		return err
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

func enterSecrets(rep *assist.Replay, entered map[string]string, credentials map[string]map[string]string) (bool, error) {
	body := map[string]any{}
	switch {
	case rep.Route == "POST /api/setup" || rep.Route == routeCreateCluster || rep.Route == routeCreateFromSpec:
		return true, addSecrets(rep, entered, credentials)
	case credentialRoute(rep.Route):
		values := credentials[purposeOf(rep)]
		body["values"] = values
	case strings.Contains(rep.Route, " /api/appliance/") || strings.Contains(rep.Route, " /api/setup/"):
		if len(rep.Body) > 0 {
			if err := json.Unmarshal(rep.Body, &body); err != nil {
				return true, fmt.Errorf("reading the change: %w", err)
			}
		}
		for name, value := range entered {
			into, field, nested := strings.Cut(name, ".")
			if !nested {
				body[name] = value
				continue
			}
			object := objectOf(body, into)
			if object == nil {
				return true, fmt.Errorf("the change has no %s", into)
			}
			object[field] = value
		}
	default:
		return false, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return true, fmt.Errorf("writing the change: %w", err)
	}
	rep.Body = raw
	return true, nil
}

const (
	cardPassphrase = "passphrase"
	cardProxyLogin = "proxy.password"
	cardIdentity   = "identity"
)

func addSecrets(rep *assist.Replay, entered map[string]string, credentials map[string]map[string]string) error {
	body := map[string]any{}
	if err := json.Unmarshal(rep.Body, &body); err != nil {
		return fmt.Errorf("reading the change: %w", err)
	}
	if key := credentials["backup"]; key != nil {
		body["backupKey"] = key
	}
	if passphrase := entered[cardPassphrase]; passphrase != "" {
		body["passphrase"] = passphrase
	}
	if identity := entered[cardIdentity]; identity != "" {
		body[cardIdentity] = identity
	}
	if proxy := objectOf(objectOf(body, "settings"), "proxy"); proxy != nil && entered[cardProxyLogin] != "" {
		proxy["password"] = entered[cardProxyLogin]
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("writing the change: %w", err)
	}
	rep.Body = raw
	return nil
}

var cardChoices = []string{deleteClusterAction, actionRestoreBackup, actionRestoreEtcd}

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

func (s *Server) accessRefusal(ctx context.Context, u user, owner string, rep *assist.Replay) string {
	var body struct {
		Switches map[string]assist.State `json:"switches"`
		Loss     assist.Loss             `json:"loss"`
	}
	if len(rep.Body) > 0 && json.Unmarshal(rep.Body, &body) != nil {
		return ""
	}
	switch {
	case rep.Values["namespace"] != "":
		key := client.ObjectKey{Namespace: rep.Values["namespace"], Name: rep.Values["name"]}
		no := ask(ctx, clusterPath(key), func(w http.ResponseWriter, r *http.Request) bool {
			_, ok := s.liveCluster(w, r, u, privChange)
			return ok
		})
		if no != nil && no.Status == http.StatusForbidden {
			return no.Message
		}
		return ""
	case rep.Values["id"] != "":
		g, err := s.grants.Grant(ctx, rep.Values["id"])
		if err != nil {
			return ""
		}
		_, raise, err := g.Split(body.Switches)
		loosens := body.Loss == assist.LossNow && g.Loss != assist.LossNow || body.Loss == assist.LossWait && g.Loss == assist.LossAsk
		if err != nil || len(raise) == 0 && !loosens {
			return ""
		}
	case tokenOwner(u) == "" && owner == person(u):
		return keyLoginRefused
	}
	if owner != person(u) {
		return "only " + owner + " approves this"
	}
	return ""
}
