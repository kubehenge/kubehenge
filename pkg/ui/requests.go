package ui

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

var errUpgrading = errors.New("Kubehenge is upgrading") //nolint:staticcheck // the product's name opens it

const (
	requestWait = 45 * time.Second
	actTimeout  = 5 * time.Minute

	createClusterAction = "create_cluster"
	upgradeAppliance    = "upgrade_appliance"
	kindSetting         = "Setting"
	kindClusterClass    = "ClusterClass"
)

var (
	errNoAssistants = conflict(noAssistants)
	errNeedsSecret  = errors.New("leave the secret out and call again: whoever approves enters it on the card")
)

func (s *Server) requestRoutes(mux router) {
	mux.HandleFunc("GET /api/assistants/requests", s.signedIn(s.listRequests))
	mux.HandleFunc("GET /api/assistants/requests/{id}", s.signedIn(s.readRequest))
	mux.HandleFunc("POST /api/assistants/requests/{id}/approve", s.signedIn(s.approveRequest))
	mux.HandleFunc("POST /api/assistants/requests/{id}/refuse", s.signedIn(s.refuseRequest))
	mux.HandleFunc("POST /api/assistants/requests/{id}/withdraw", s.signedIn(s.handleWithdraw))
}

func (s *Server) AskChange(ctx context.Context, grantID, action string, args *assist.Args, reason string) (assist.Request, error) {
	var none assist.Request
	store := s.grants
	if store == nil {
		return none, errNoAssistants
	}
	if s.upgrading() {
		return none, errUpgrading
	}
	grant, err := store.Grant(ctx, grantID)
	if err != nil {
		return none, err //nolint:wrapcheck // the store's own words
	}
	u, err := s.grantUser(ctx, store, grant)
	if err != nil {
		return none, err
	}
	args.Grant = ""
	if action == assist.ActionChangeAccess {
		args.Grant = grant.ID
	}
	if err = instead(ctx, u, action, args); err != nil {
		return none, err
	}
	if err = s.settle(ctx, u, action, args); err != nil {
		return none, err
	}
	rep, err := assist.ReplayOf(action, args)
	if err != nil {
		return none, err //nolint:wrapcheck // the replay's own words
	}
	p, secrets, no := s.previewReplay(ctx, u, action, &rep)
	if no != nil {
		return none, errors.New(no.Message)
	}
	d := s.decide(ctx, u, grant, action, p, secrets, args.Answers)
	if d.Verdict == assist.Refuse {
		if d.Code == assist.CodeReadOnly || d.Code == assist.CodeSwitchOff {
			return none, allowQuestion(action, d)
		}
		return none, errors.New(d.Reason)
	}
	if err = s.consequences(ctx, u, action, args, p); err != nil {
		return none, err
	}
	canonical, err := args.Canonical()
	if err != nil {
		return none, err //nolint:wrapcheck // the replay's own words
	}
	digest, raw, err := p.digest()
	if err != nil {
		return none, err
	}
	wanted := &assist.Request{
		Grant: grant.ID, Action: action, Args: canonical, Reason: reason, Clusters: p.clusters(),
		Preview: raw, Digest: digest, Secrets: secrets, State: stage(d.Verdict), Answers: args.Answers,
	}
	if d.Code == assist.CodeReadOnly {
		wanted.Held = d.Reason
	}
	if wanted.Opened, err = s.openedFor(&rep); err != nil {
		return none, err
	}
	return s.submit(ctx, store, wanted, u)
}

func (s *Server) openedFor(rep *assist.Replay) (json.RawMessage, error) {
	if rep.Route != routeSetup || s.Appliance == nil {
		return nil, nil
	}
	saved := s.Appliance.SavedSettings()
	if saved == nil {
		return nil, nil
	}
	raw, err := json.Marshal(saved.Redacted())
	if err != nil {
		return nil, fmt.Errorf("keeping the settings the request was read with: %w", err)
	}
	return raw, nil
}

func (s *Server) submit(ctx context.Context, store *assist.Store, wanted *assist.Request, u user) (assist.Request, error) {
	var none assist.Request
	q, added, err := store.Submit(ctx, wanted)
	switch {
	case err != nil:
		if added {
			_, finished := store.Finish(ctx, q.ID, assist.Failed, err.Error())
			err = errors.Join(err, finished)
		}
		return none, notTaken(ctx, store, wanted, err)
	case !added:
		return q, nil
	case q.State == assist.Waiting:
		s.tellWaiting(&q)
		return q, nil
	case q.State == assist.Delayed:
		return s.delay(ctx, store, &q, u)
	}
	return s.act(ctx, store, &q, u, false)
}

func stage(v assist.Verdict) assist.RequestState {
	switch v {
	case assist.Run:
		return assist.Acting
	case assist.Delay:
		return assist.Delayed
	case assist.Wait, assist.Refuse:
	}
	return assist.Waiting
}

func (s *Server) AwaitRequest(ctx context.Context, grantID, id string) (assist.Request, error) {
	store := s.grants
	if store == nil {
		return assist.Request{}, errNoAssistants
	}
	q, err := ownRequest(ctx, store, grantID, id)
	if err != nil {
		return q, err
	}
	q, err = await(ctx, store, id)
	s.outcomeOf(&q)
	return q, err
}

func (s *Server) WithdrawRequest(ctx context.Context, grantID, id string) (assist.Request, error) {
	store := s.grants
	if store == nil {
		return assist.Request{}, errNoAssistants
	}
	if q, err := ownRequest(ctx, store, grantID, id); err != nil {
		return q, err
	}
	return closed(store.Close(ctx, id, assist.Withdrawn, "", ""))
}

func ownRequest(ctx context.Context, store *assist.Store, grantID, id string) (assist.Request, error) {
	q, err := store.Request(ctx, id)
	if err == nil && q.Grant != grantID {
		return assist.Request{}, assist.ErrNoRequest
	}
	return q, err //nolint:wrapcheck // the store's own words
}

func closed(q assist.Request, err error) (assist.Request, error) { //nolint:gocritic // it takes a store call's results as they come
	if errors.Is(err, assist.ErrCounter) {
		err = nil
	}
	return q, err
}

func await(ctx context.Context, store *assist.Store, id string) (assist.Request, error) {
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	for {
		changed := store.Changed()
		q, err := store.Request(ctx, id)
		if err != nil || !q.Open() {
			return q, err //nolint:wrapcheck // the store's own words
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return q, nil
		}
	}
}

func (s *Server) grantUser(ctx context.Context, store *assist.Store, g *assist.Grant) (user, error) {
	token, err := store.PVEToken(ctx, g.ID)
	if err != nil {
		return user{}, err //nolint:wrapcheck // the store's own words
	}
	ticket, err := s.Accounts.TokenUser(ctx, token)
	if err != nil {
		return user{}, fmt.Errorf("signing in as %s: %w", g.Person, err)
	}
	if person(user{ticket: ticket}) != g.Person {
		return user{}, fmt.Errorf("the assistant's token is not %s's", g.Person)
	}
	bounded, cancel := context.WithTimeout(ctx, kubeAnswers)
	defer cancel()
	return s.kubeUser(bounded, user{ticket: ticket})
}

const kubeAnswers = 5 * time.Second

func (s *Server) kubeUser(ctx context.Context, u user) (user, error) {
	if u.kube = s.currentKube(); u.kube == nil {
		return u, nil
	}
	var err error
	if u.namespaces, err = s.namespaces(ctx, u.kube); err != nil {
		return u, fmt.Errorf("reading the management cluster: %w", err)
	}
	return u, nil
}

func (s *Server) decide(ctx context.Context, u user, g *assist.Grant, action string, p *preview, secrets []string, answers map[string]string) assist.Decision {
	clusters := p.clusters()
	facts := &assist.Facts{Loses: !p.oneWorker && len(p.Lost) > 0, NeedsSecret: len(secrets) > 0, Clusters: clusters}
	i := slices.IndexFunc(p.Warnings, func(w previewWarning) bool {
		return w.Stops && (w.Code != warnFindings || answers["findings"] != "accept")
	})
	if i >= 0 {
		facts.Warning = p.Warnings[i].Text
	}
	banned := s.noAllowed(ctx)
	forbidden := banned != nil
	call := assist.Call{
		Grant: g, Action: action, Facts: facts, ReadOnly: readOnlyMarks(ctx, u, clusters),
		NoAllowed: &forbidden, Now: s.now(),
	}
	d := assist.Decide(&call)
	strictness := []assist.Verdict{assist.Run, assist.Delay, assist.Wait, assist.Refuse}
	for _, also := range p.also {
		call.Action = also
		if more := assist.Decide(&call); slices.Index(strictness, more.Verdict) > slices.Index(strictness, d.Verdict) {
			d = more
			if d.Code == assist.CodeSwitchOff {
				d.Reason = actionTitle(also) + " is switched off for this assistant"
				d.Action = also
			}
		}
	}
	if d.Code == assist.CodeAllowedBanned {
		d.Reason = banned.Error()
	}
	return d
}

func readOnlyMarks(ctx context.Context, u user, clusters []string) map[string]bool {
	marks := map[string]bool{}
	for _, name := range clusters {
		if u.kube == nil {
			return nil
		}
		ns, n, _ := strings.Cut(name, "/")
		c := &clusterv1.Cluster{}
		err := u.kube.Get(ctx, client.ObjectKey{Namespace: ns, Name: n}, c)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return nil
		case assist.ReadOnly(c.Annotations):
			marks[name] = true
		}
	}
	return marks
}

func (p *preview) clusters() []string {
	var names []string
	for _, item := range p.Touched {
		if item.Kind == kindCluster && !slices.Contains(names, item.Name) {
			names = append(names, item.Name)
		}
	}
	slices.Sort(names)
	return names
}

var liveFigures = regexp.MustCompile(`[0-9.]+ [KMGT]iB free|, last requested [0-9-]+`)

func (p *preview) digest() (string, json.RawMessage, error) {
	byName := func(a, b previewItem) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name)) }
	slices.SortFunc(p.Read, func(a, b previewObject) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name)) })
	slices.SortFunc(p.Touched, byName)
	slices.SortFunc(p.Lost, byName)
	slices.SortFunc(p.Kept, byName)
	slices.SortFunc(p.Changes, func(a, b previewChange) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.New, b.New)) })
	slices.SortFunc(p.Warnings, func(a, b previewWarning) int { return cmp.Or(cmp.Compare(a.Code, b.Code), cmp.Compare(a.Text, b.Text)) })
	raw, err := json.Marshal(p)
	if err != nil {
		return "", nil, fmt.Errorf("writing the preview: %w", err)
	}
	effect := preview{Touched: p.Touched, Lost: p.Lost, Changes: p.Changes}
	for _, o := range p.Read {
		if o.Kind == kindCluster {
			effect.Read = append(effect.Read, previewObject{Kind: o.Kind, Name: o.Name, UID: o.UID})
		}
	}
	for _, w := range p.Warnings {
		if w.Stops {
			w.Text = liveFigures.ReplaceAllString(w.Text, "")
			effect.Warnings = append(effect.Warnings, w)
		}
	}
	content, err := json.Marshal(&effect)
	if err != nil {
		return "", nil, fmt.Errorf("writing the preview: %w", err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), raw, nil
}

func (s *Server) act(ctx context.Context, store *assist.Store, q *assist.Request, u user, approved bool) (assist.Request, error) { //nolint:revive // whether a person approved is a fact of the run
	s.changing.Lock()
	defer s.changing.Unlock()
	ctx, cancel := context.WithTimeout(context.WithValue(context.WithoutCancel(ctx), askedKey{}, q), actTimeout)
	defer cancel()
	state, outcome, later := s.perform(ctx, store, q, u, approved)
	if later == nil {
		s.approvers.Delete(q.ID)
		return closed(store.Finish(ctx, q.ID, state, outcome))
	}
	kept, err := closed(store.Postpone(ctx, q.ID, later))
	if err == nil && (!approved || later.Backup != nil) && kept.State == assist.Waiting && kept.By == "" {
		s.tellWaiting(&kept)
	}
	return kept, err
}

func (s *Server) perform(ctx context.Context, store *assist.Store, q *assist.Request, u user, approved bool) (assist.RequestState, string, *assist.Later) {
	rep, err := replayOfRequest(q)
	if err != nil {
		return assist.Outdated, err.Error(), nil
	}
	u.approved = approved
	due := approved || !q.RunsAt.IsZero()
	busy := &assist.Later{Why: "the cluster is busy", Keep: true}
	p, secrets, no := s.previewReplay(ctx, u, q.Action, &rep)
	if no != nil {
		switch {
		case due && clusterBusy(ctx, u, q.Clusters):
			return assist.Waiting, "", busy
		case due && no.Status >= http.StatusInternalServerError:
			return assist.Waiting, "", &assist.Later{Why: no.Message, Keep: !approved}
		}
		return assist.Outdated, no.Message, nil
	}
	digest, raw, err := p.digest()
	if err != nil {
		return assist.Outdated, err.Error(), nil
	}
	if digest != q.Digest || !slices.Equal(secrets, q.Secrets) {
		return assist.Waiting, "", &assist.Later{
			Why: "what this does has changed", Preview: raw, Digest: digest, Secrets: secrets, Clusters: p.clusters(),
		}
	}
	grant, err := store.Grant(ctx, q.Grant)
	if err != nil {
		return assist.Cancelled, err.Error(), nil
	}
	switch d := s.decide(ctx, u, grant, q.Action, p, secrets, answersOf(q)); {
	case d.Verdict == assist.Refuse:
		return assist.Cancelled, d.Reason, nil
	case !approved && d.Verdict != assist.Run && (q.RunsAt.IsZero() || d.Verdict != assist.Delay):
		return assist.Waiting, "", &assist.Later{Why: d.Reason}
	}
	if notes := p.noted(); notes != "" {
		s.Log.InfoContext(ctx, "assistant's change has notes", "user", q.Person, "assistant", q.Assistant,
			"action", requestTitle(q), "cluster", strings.Join(q.Clusters, ", "), "notes", notes)
	}
	if later := s.beforeSend(ctx, u, q, &rep, approved); later != nil {
		return assist.Waiting, "", later
	}
	state, outcome := s.sendChecked(ctx, u, q, &rep, p.generation)
	if state == assist.Failed && due && clusterBusy(ctx, u, q.Clusters) {
		return assist.Waiting, "", busy
	}
	return state, outcome, nil
}

func (s *Server) sendChecked(ctx context.Context, u user, q *assist.Request, rep *assist.Replay, generation int64) (assist.RequestState, string) {
	state, outcome, answer := s.dispatch(ctx, u, rep, generation)
	var renewed managementAutomatic
	if state == assist.Done && rep.Route == "POST /api/appliance/upgrades/management/token" && json.Unmarshal(answer, &renewed) == nil && renewed.Left != "" {
		outcome = "Old token " + renewed.Left + " is left. Delete it in Proxmox VE."
	}
	var token createdAPIToken
	if state == assist.Done && rep.Method == http.MethodPost && rep.Path == "/api/tokens" && json.Unmarshal(answer, &token) == nil {
		s.minted.Store(q.ID, token.ID+"="+token.Secret)
	}
	return state, outcome
}

func (s *Server) beforeSend(ctx context.Context, u user, q *assist.Request, rep *assist.Replay, approved bool) *assist.Later {
	if later := s.backupGate(ctx, u, q, rep, approved); later != nil {
		return later
	}
	if len(q.Secrets) == 0 {
		return nil
	}
	if err := s.storeSecrets(ctx, u, q, rep); err != nil {
		return &assist.Later{Why: err.Error()}
	}
	return nil
}

func (p *preview) noted() string {
	var notes []string
	for _, w := range p.Warnings {
		if !w.Stops {
			notes = append(notes, w.Text)
		}
	}
	return strings.Join(notes, "; ")
}

func replayOfRequest(q *assist.Request) (assist.Replay, error) {
	var args assist.Args
	if err := json.Unmarshal(q.Args, &args); err != nil {
		return assist.Replay{}, fmt.Errorf("reading the request: %w", err)
	}
	rep, err := assist.ReplayOf(q.Action, &args)
	rep.Opened = q.Opened
	return rep, err //nolint:wrapcheck // the replay's own words
}

func clusterBusy(ctx context.Context, u user, clusters []string) bool {
	return u.kube != nil && slices.ContainsFunc(clusters, func(name string) bool {
		ns, n, _ := strings.Cut(name, "/")
		c := &clusterv1.Cluster{}
		return u.kube.Get(ctx, client.ObjectKey{Namespace: ns, Name: n}, c) == nil && provisioner.Busy(c) != ""
	})
}

type callerKey struct{}

type caller struct{ user user }

func (s *Server) serve(ctx context.Context, u user, rep *assist.Replay, generation int64) (*answer, error) {
	s.inner.once.Do(func() {
		s.inner.mux = http.NewServeMux()
		s.routes(s.inner.mux)
	})
	body, contentType := []byte(rep.Body), "application/json"
	if rep.Route == "PUT /api/appliance/certificate" {
		var err error
		if body, contentType, err = certificateUploadOf(rep.Body); err != nil {
			return nil, err
		}
	}
	r, err := http.NewRequestWithContext(context.WithValue(ctx, callerKey{}, caller{user: u}), rep.Method, rep.Path, bytes.NewReader(body)) //nolint:gosec // served by the interface's own routes, never sent
	if err != nil {
		return nil, fmt.Errorf("writing the request: %w", err)
	}
	if rep.Body != nil {
		r.Header.Set("Content-Type", contentType)
	}
	if generation > 0 {
		r.Header.Set(generationHeader, strconv.FormatInt(generation, 10))
	}
	if rep.Stamp != "" {
		r.Header.Set(settingsHeader, rep.Stamp)
	}
	a := &answer{header: http.Header{}, status: http.StatusOK}
	s.inner.mux.ServeHTTP(a, r)
	return a, nil
}

func (a *answer) refusal() string {
	said := struct {
		Error string `json:"error"`
	}{}
	if a.status >= http.StatusBadRequest && json.Unmarshal(a.body.Bytes(), &said) != nil {
		said.Error = http.StatusText(a.status)
	}
	return said.Error
}

func (s *Server) dispatch(ctx context.Context, u user, rep *assist.Replay, generation int64) (assist.RequestState, string, []byte) {
	if s.demo != nil {
		state, outcome := s.dispatchDemo(ctx, u, rep, generation)
		return state, outcome, nil
	}
	a, err := s.serve(ctx, u, rep, generation)
	if err != nil {
		return assist.Failed, err.Error(), nil
	}
	switch {
	case a.status < http.StatusBadRequest:
		return assist.Done, "", a.body.Bytes()
	case a.status >= http.StatusInternalServerError || ctx.Err() != nil:
		return assist.Unknown, a.refusal(), nil
	}
	return assist.Failed, a.refusal(), nil
}

func readSettings(body json.RawMessage, into any) *previewRefusal {
	if len(body) == 0 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil && !errors.Is(err, io.EOF) {
		return &previewRefusal{Status: http.StatusBadRequest, Message: "the settings are not as the change takes them: " + err.Error()}
	}
	return nil
}

type applianceVersion struct {
	Version string `json:"version"`
}

func (s *Server) previewReplay(ctx context.Context, u user, action string, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	if action == assist.ActionChangeAccess {
		p, no := s.accessPreview(ctx, u, rep)
		return p, nil, no
	}
	key := client.ObjectKey{Namespace: rep.Values["namespace"], Name: rep.Values["name"]}
	if u.kube == nil && (key.Namespace != "" || rep.Route == routeCreateCluster || rep.Route == routeCreateFromSpec) {
		return nil, nil, &previewRefusal{Status: http.StatusServiceUnavailable, Message: "the management cluster is not set up yet"}
	}
	machine := rep.Values["machine"]
	var p *preview
	var no *previewRefusal
	switch rep.Route {
	case routeCreateCluster:
		return s.previewCreate(ctx, u, action, rep.Body)
	case routeCreateFromSpec:
		return s.previewSpec(ctx, u, action, rep.Body)
	case "PATCH /api/clusters/{namespace}/{name}":
		return s.previewChangeCluster(ctx, u, key, action, rep.Body)
	case "DELETE /api/clusters/{namespace}/{name}/machines/{machine}":
		p, no = s.previewRemoveMachine(ctx, u, key, machine)
	case "PUT /api/clusters/{namespace}/{name}/machines/{machine}/cordon", "DELETE /api/clusters/{namespace}/{name}/machines/{machine}/cordon":
		p, no = s.previewCordon(ctx, u, key, machine, rep.Method == http.MethodPut)
	case "PUT /api/clusters/{namespace}/{name}/silence", "PUT /api/clusters/{namespace}/{name}/machines/{machine}/silence":
		p, no = withSettings(rep.Body, func(req *silenceRequest) (*preview, *previewRefusal) {
			return s.previewSilence(ctx, u, key, machine, req)
		})
	case "DELETE /api/clusters/{namespace}/{name}/silence", "DELETE /api/clusters/{namespace}/{name}/machines/{machine}/silence":
		p, no = s.previewSilence(ctx, u, key, machine, nil)
	case "POST /api/clusters/{namespace}/{name}/etcd-defrag":
		p, no = s.previewDefrag(ctx, u, key)
	case "DELETE /api/clusters/{namespace}/{name}/talos-upgrade-failure":
		p, no = s.previewRetryTalosUpgrade(ctx, u, key)
	case "POST /api/clusters/{namespace}/{name}/addon-changes":
		p, no = s.previewAddonChanges(ctx, u, key)
	case "POST /api/clusters/{namespace}/{name}/machines/{machine}/reboot":
		p, no = s.previewRebootMachine(ctx, u, key, machine)
	case "PUT /api/clusters/{namespace}/{name}/machines/{machine}/replacement":
		p, no = s.previewReplaceMachine(ctx, u, key, machine)
	case "DELETE /api/clusters/{namespace}/{name}/machines/{machine}/replacement":
		p, no = s.previewKeepMachine(ctx, u, key, machine)
	case "DELETE /api/clusters/{namespace}/{name}":
		p, no = withSettings(rep.Body, func(req *confirmRequest) (*preview, *previewRefusal) {
			return s.previewDeleteCluster(ctx, u, key, req)
		})
	case "PUT /api/clusters/{namespace}/{name}/machines/{machine}/forgotten":
		p, no = s.previewForgetMachine(ctx, u, key, machine)
	case "POST /api/clusters/{namespace}/{name}/abandon-deletion":
		p, no = s.previewAbandonDeletion(ctx, u, key)
	case "POST /api/clusters/{namespace}/{name}/gitops/rotate-key":
		p, no = s.previewRotateDeployKey(ctx, u, key)
	default:
		return s.previewData(ctx, u, key, rep)
	}
	if no != nil {
		return nil, nil, no
	}
	return p, nil, nil
}

func (s *Server) previewData(ctx context.Context, u user, key client.ObjectKey, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	var p *preview
	var no *previewRefusal
	switch rep.Route {
	case "POST /api/clusters/{namespace}/{name}/backups":
		p, no = s.previewBackUp(ctx, u, key)
	case "POST /api/clusters/{namespace}/{name}/etcd-snapshots":
		p, no = s.previewEtcdSnapshot(ctx, u, key)
	case "DELETE /api/clusters/{namespace}/{name}/backups/{backup}":
		p, no = s.previewDeleteBackup(ctx, u, key, rep.Values["backup"])
	case "DELETE /api/removed-etcd-snapshots/{namespace}/{name}":
		p, no = s.previewDeleteRemovedSnapshots(ctx, u, key)
	case "POST /api/clusters/{namespace}/{name}/restores":
		p, no = withSettings(rep.Body, func(req *restoreRequest) (*preview, *previewRefusal) {
			return s.previewRestoreBackup(ctx, u, key, req)
		})
	case "POST /api/clusters/{namespace}/{name}/etcd-restores":
		p, no = withSettings(rep.Body, func(req *etcdRestoreRequest) (*preview, *previewRefusal) {
			return s.previewRestoreEtcd(ctx, u, key, req.Snapshot)
		})
	case "POST /api/clusters/{namespace}/{name}/control-plane-recovery":
		p, no = withSettings(rep.Body, func(req *recoveryRequest) (*preview, *previewRefusal) {
			return s.previewRecoverControlPlane(ctx, u, key, req.Machine)
		})
	default:
		return s.previewAppliance(ctx, u, rep)
	}
	if no != nil {
		return nil, nil, no
	}
	return p, nil, nil
}

func (s *Server) previewAppliance(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	version := rep.Values["version"]
	vmid, _ := strconv.Atoi(rep.Values["vmid"])
	var p *preview
	var no *previewRefusal
	switch rep.Route {
	case "POST /api/notifications/test":
		p, no = s.previewTestNotifications(ctx, u)
	case "POST /api/appliance/etcd-backups/snapshots":
		p, no = s.previewManagementSnapshot(ctx, u)
	case "DELETE /api/appliance/etcd-backups":
		p, no = s.previewStopManagementBackups(ctx, u)
	case "DELETE /api/appliance/upgrades/management":
		p, no = s.previewStopUnattended(ctx, u)
	case "POST /api/templates/refresh":
		p, no = s.previewRefreshTemplates(ctx, u)
	case "POST /api/release-pins":
		p, no = withSettings(rep.Body, func(req *releasePinRequest) (*preview, *previewRefusal) {
			return s.previewAddPin(ctx, u, req)
		})
	case "DELETE /api/release-pins/{version}":
		p, no = s.previewRemovePin(ctx, u, version)
	case "POST /api/appliance/upgrades":
		p, no = withSettings(rep.Body, func(req *applianceVersion) (*preview, *previewRefusal) {
			return s.previewApplianceUpgrade(ctx, u, req.Version)
		})
	case "PUT /api/appliance/upgrades/settings":
		p, no = withSettings(rep.Body, func(req *UpgradeSettings) (*preview, *previewRefusal) {
			return s.previewUpgradeSettings(ctx, u, *req)
		})
	case routeSetup:
		return s.previewSetup(ctx, u, rep)
	case "POST /api/templates":
		p, no = withSettings(rep.Body, func(req *templateRequest) (*preview, *previewRefusal) {
			return s.previewBuildTemplate(ctx, u, req)
		})
	case "POST /api/templates/{vmid}/rollout":
		p, no = s.previewRollOut(ctx, u, vmid)
	case "DELETE /api/templates/{vmid}":
		p, no = s.previewDeleteTemplate(ctx, u, vmid)
	case "POST /api/appliance/backup-job":
		p, no = s.previewApplianceBackup(ctx, u)
	default:
		return s.previewOffered(ctx, u, rep)
	}
	if no != nil {
		return nil, nil, no
	}
	return p, nil, nil
}

func withSettings[T any](body json.RawMessage, then func(*T) (*preview, *previewRefusal)) (*preview, *previewRefusal) {
	var req T
	if no := readSettings(body, &req); no != nil {
		return nil, no
	}
	return then(&req)
}

func (s *Server) previewSetup(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	var req struct {
		Settings appliance.Settings `json:"settings"`
	}
	if no := readSettings(rep.Body, &req); no != nil {
		return nil, nil, no
	}
	proxy := req.Settings.Proxy
	if proxy != nil && proxy.Password != "" {
		return nil, nil, &previewRefusal{Status: http.StatusUnprocessableEntity, Message: errNeedsSecret.Error()}
	}
	if s.Appliance != nil {
		rep.Stamp = s.Appliance.SettingsStamp()
		if no := s.rebaseSetup(rep, &req.Settings); no != nil {
			return nil, nil, no
		}
	}
	proxy = req.Settings.Proxy
	p, no := s.previewManagementChange(ctx, u, &req.Settings)
	if no != nil {
		return nil, nil, no
	}
	var secrets []string
	if s.Appliance.PassphraseNeeded() {
		secrets = append(secrets, cardPassphrase)
	}
	if proxy != nil && proxy.User != "" && proxy.Password == "" {
		secrets = append(secrets, cardProxyLogin)
	}
	return p, secrets, nil
}

func (s *Server) rebaseSetup(rep *assist.Replay, settings *appliance.Settings) *previewRefusal {
	saved := s.Appliance.SavedSettings()
	if rep.Opened == nil || saved == nil {
		return nil
	}
	failed := func(err error) *previewRefusal {
		return &previewRefusal{Status: http.StatusInternalServerError, Message: err.Error()}
	}
	var opened appliance.Settings
	if err := json.Unmarshal(rep.Opened, &opened); err != nil {
		return failed(err)
	}
	merged, clashes, err := appliance.Rebase(&opened, settings, saved.Redacted())
	if err != nil {
		return failed(err)
	}
	if len(clashes) > 0 {
		return &previewRefusal{Status: http.StatusConflict, Message: strings.Join(clashes, ", ") + " changed meanwhile in the management settings. Ask again"}
	}
	*settings = *merged
	if rep.Body, err = json.Marshal(map[string]any{"settings": merged}); err != nil {
		return failed(err)
	}
	return nil
}

func (p *preview) classified(changes []assist.Change, action string) ([]string, *previewRefusal) {
	var secrets []string
	for _, c := range changes {
		if c.Action != action {
			return nil, &previewRefusal{Status: http.StatusConflict, Message: "this is " + c.Action + ": call that tool"}
		}
		p.change(c.Field, c.Old, c.New)
		if c.Lost {
			p.lose(kindSetting, c.Field)
		}
		if c.Weaker {
			p.note(warnGuardWeaker, c.Field+" is weaker")
		}
		if c.Credential {
			secrets = append(secrets, secretNames(c.Field)...)
		}
	}
	slices.Sort(secrets)
	return slices.Compact(secrets), nil
}

func (p *preview) costs(ch *changed) {
	if provisioner.RemovesEveryWorker(ch.before, ch.c) {
		p.note(warnEveryWorker, provisioner.NoWorkersLeft)
	}
	if provisioner.SwitchesCISOff(ch.before, ch.c) {
		p.stop(warnCISOff, provisioner.CISSwitchedOff)
	}
}

func (s *Server) previewChangeCluster(ctx context.Context, u user, key client.ObjectKey, action string, body json.RawMessage) (*preview, []string, *previewRefusal) {
	var req changeRequest
	if no := readSettings(body, &req); no != nil {
		return nil, nil, no
	}
	var ch *changed
	class := &clusterv1.ClusterClass{}
	warnCtx, warned := collectWarnings(ctx)
	no := ask(warnCtx, clusterPath(key), func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		if ch, ok = s.prepareChange(w, r, u, &req); !ok {
			return false
		}
		ref := ch.before.Spec.Topology.ClassRef
		classKey := client.ObjectKey{Namespace: classNamespace(ref.Namespace, ch.before.Namespace), Name: ref.Name}
		err := u.kube.Get(r.Context(), classKey, class)
		if err == nil {
			err = u.kube.Update(r.Context(), ch.c, client.DryRunAll)
		}
		if err != nil {
			s.kubeError(w, r, err)
			return false
		}
		return true
	})
	if no != nil {
		return nil, nil, no
	}
	p := &preview{generation: ch.before.Generation}
	s.previewCluster(ctx, u, p, ch.before)
	p.read(kindClusterClass, class)
	changes := assist.Classify(ch.before, ch.c, class, s.siteMirrors()...)
	if len(changes) == 0 {
		return nil, nil, &previewRefusal{Status: http.StatusConflict, Message: "nothing would change"}
	}
	secrets, no := p.classified(changes, action)
	if no != nil {
		return nil, nil, no
	}
	p.costs(ch)
	if refused := s.refusedPods(ctx, u, ch.before, ch.c); refused != "" {
		p.note(warnRefusedPods, refused)
	}
	if action != "pause_or_resume_cluster" {
		plan := planned(ch, provisioner.VariableReach(class))
		p.machineEffect(ch, plan)
		if dist, _ := distribution(ch.before.Spec.Topology.ClassRef.Name); action == assist.ActionUpgrade && dist == string(templates.Talos) {
			p.Effect, p.Replaced = "", 0
		}
		for _, warning := range planWarnings(ch.c, plan) {
			p.note(warnPlan, warning)
		}
	}
	if version := ch.c.Spec.Topology.Version; version != ch.before.Spec.Topology.Version {
		found := s.checkUpgrade(ctx, u, ch.before, version)
		found.Unacknowledged(ch.before, version)
		if !found.Clean() {
			p.stop(warnFindings, strings.Join(found.Lines(), " "))
		}
	}
	p.admitted(*warned)
	p, no = p.done()
	return p, secrets, no
}

type requestView struct {
	assist.Request

	Title         string         `json:"title"`
	Confirm       string         `json:"confirm,omitempty"`
	Input         []assist.Input `json:"input,omitempty"`
	Once          string         `json:"once,omitempty"`
	CannotApprove string         `json:"cannotApprove,omitempty"`
}

func actionTitle(name string) string {
	if i := slices.IndexFunc(assist.Actions, func(a assist.Action) bool { return a.Name == name }); i >= 0 {
		return assist.Actions[i].Title
	}
	return name
}

func requestTitle(q *assist.Request) string {
	if r, ok := assist.ReverseOf(q.Action, q.Preview); ok {
		return r.Button
	}
	return actionTitle(q.Action)
}

func (s *Server) viewRequest(q *assist.Request) requestView {
	shown := *q
	s.outcomeOf(&shown)
	v := requestView{Request: shown, Title: requestTitle(q)}
	if rep, err := replayOfRequest(q); err == nil {
		if rep.Route == routeCreateFromSpec {
			rep.Body = createdBySpec(rep.Body)
		}
		v.Confirm, v.Input = rep.Confirm, changingInput(q, assist.InputOf(&rep))
	}
	v.Args, v.Opened = nil, nil
	return v
}

func changingInput(q *assist.Request, inputs []assist.Input) []assist.Input {
	var p preview
	switch q.Action {
	case assist.ActionSettings, assist.ActionLossy, assist.ActionTrust:
	default:
		return inputs
	}
	if json.Unmarshal(q.Preview, &p) != nil || len(p.Changes) == 0 {
		return inputs
	}
	names := make([]string, len(p.Changes))
	for i, c := range p.Changes {
		names[i] = c.Name
	}
	return assist.Changing(inputs, names)
}

func (s *Server) viewFor(ctx context.Context, u user, q *assist.Request) requestView {
	v := s.viewRequest(q)
	if q.State == assist.Waiting || q.State == assist.Delayed {
		v.CannotApprove = s.cannotApprove(ctx, u, q)
	}
	return v
}

func (s *Server) cannotApprove(ctx context.Context, u user, q *assist.Request) string {
	u, err := s.kubeUser(ctx, u)
	if err != nil {
		return ""
	}
	rep, err := replayOfRequest(q)
	if err != nil {
		return ""
	}
	if q.Action == assist.ActionChangeAccess {
		return s.accessRefusal(ctx, u, q.Person, &rep)
	}
	if _, _, no := s.previewReplay(ctx, u, q.Action, &rep); no != nil && no.Status == http.StatusForbidden {
		return no.Message
	}
	return ""
}

func (s *Server) outcomeOf(q *assist.Request) {
	if q.Action != upgradeAppliance || q.State != assist.Done && q.State != assist.Unknown {
		return
	}
	var args assist.Args
	if json.Unmarshal(q.Args, &args) != nil {
		return
	}
	if args.Version == release.Version {
		q.State, q.Outcome = assist.Done, ""
		return
	}
	now := s.upgradeNow()
	if now.To != args.Version {
		return
	}
	switch now.State {
	case appliance.StateFailed:
		q.State, q.Outcome = assist.Failed, now.Error
	case appliance.StateUpdating:
		q.State = assist.Acting
	}
}

func (s *Server) sees(ctx context.Context, u user, q *assist.Request) bool {
	if by, _, _ := strings.Cut(q.By, "!"); q.Person == person(u) || by == person(u) {
		return true
	}
	if q.Action == createClusterAction {
		return ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
			return s.require(w, r, u, s.workloadPoolPath(), privChange)
		}) == nil
	}
	if len(q.Clusters) == 0 {
		return ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
			return s.require(w, r, u, "/", setupPrivileges...)
		}) == nil
	}
	u, err := s.kubeUser(ctx, u)
	if err != nil || u.kube == nil {
		return false
	}
	return !slices.ContainsFunc(q.Clusters, func(name string) bool {
		ns, n, _ := strings.Cut(name, "/")
		return ask(ctx, clusterPath(client.ObjectKey{Namespace: ns, Name: n}), func(w http.ResponseWriter, r *http.Request) bool {
			_, _, ok := s.cluster(w, r, u, privChange)
			return ok
		}) != nil
	})
}

func (s *Server) requestStore(w http.ResponseWriter) (*assist.Store, bool) {
	if s.grants == nil {
		writeError(w, http.StatusNotFound, errNoAssistants.Error())
		return nil, false
	}
	return s.grants, true
}

func (s *Server) requestError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, assist.ErrNoRequest):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, assist.ErrNotWaiting):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.Log.ErrorContext(r.Context(), "assistant request failed", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) seenRequest(w http.ResponseWriter, r *http.Request, u user) (*assist.Store, assist.Request, bool) {
	store, ok := s.requestStore(w)
	if !ok {
		return nil, assist.Request{}, false
	}
	q, err := store.Request(r.Context(), r.PathValue("id"))
	if err == nil && !s.sees(r.Context(), u, &q) {
		err = assist.ErrNoRequest
	}
	if err != nil {
		s.requestError(w, r, err)
		return nil, assist.Request{}, false
	}
	return store, q, true
}

func (s *Server) listRequests(w http.ResponseWriter, r *http.Request, u user) {
	store, ok := s.requestStore(w)
	if !ok {
		return
	}
	all, err := store.Requests(r.Context())
	if err != nil {
		s.requestError(w, r, err)
		return
	}
	views := []requestView{}
	slices.Reverse(all)
	for i := range all {
		if s.sees(r.Context(), u, &all[i]) {
			views = append(views, s.viewFor(r.Context(), u, &all[i]))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": views})
}

func (s *Server) readRequest(w http.ResponseWriter, r *http.Request, u user) {
	store, q, ok := s.seenRequest(w, r, u)
	if !ok {
		return
	}
	if r.URL.Query().Get("wait") == "true" {
		var err error
		if q, err = await(r.Context(), store, q.ID); err != nil {
			s.requestError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.viewFor(r.Context(), u, &q))
}

type decisionRequest struct {
	Confirm string            `json:"confirm"`
	Note    string            `json:"note"`
	Digest  string            `json:"digest"`
	Answers map[string]string `json:"answers,omitempty"`
	Secrets map[string]string `json:"secrets,omitempty"`
}

func (s *Server) approveRequest(w http.ResponseWriter, r *http.Request, u user) {
	if _, own := r.Context().Value(callerKey{}).(caller); own {
		writeError(w, http.StatusForbidden, "a person approves this")
		return
	}
	var req decisionRequest
	if !readJSON(w, r, &req) {
		return
	}
	store, q, ok := s.seenRequest(w, r, u)
	if !ok {
		return
	}
	switch v := s.viewRequest(&q); {
	case q.State != assist.Waiting && q.State != assist.Delayed:
		s.requestError(w, r, assist.ErrNotWaiting)
	case req.Digest != "" && req.Digest != q.Digest:
		writeJSON(w, http.StatusOK, v)
	case v.Confirm != "" && req.Confirm != v.Confirm:
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("confirm with %q", v.Confirm))
	default:
		if why := s.cannotApprove(r.Context(), u, &q); why != "" {
			writeError(w, http.StatusForbidden, why+". It waits for someone who may approve it")
			return
		}
		if _, status, problem := credentialsOf(q.Action, q.Secrets, req.Secrets); problem != "" {
			writeError(w, status, problem)
			return
		}
		if why := s.wrongKey(r.Context(), u, &q, req.Secrets[cardIdentity]); why != "" {
			writeError(w, http.StatusUnprocessableEntity, why)
			return
		}
		if !s.tick(w, r, u, store, &q, req.Answers) {
			return
		}
		s.approve(w, r, u, store, q.ID, req.Note, req.Secrets)
	}
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request, u user, store *assist.Store, id, note string, secrets map[string]string) {
	ctx := r.Context()
	u, err := s.kubeUser(ctx, u)
	if err != nil {
		s.requestError(w, r, err)
		return
	}
	if _, _, err = s.assistantsState(ctx); err != nil {
		s.assistantError(w, r, unreadState(err))
		return
	}
	q, err := store.Claim(ctx, id, u.ticket.Username, note)
	if err != nil {
		if errors.Is(err, assist.ErrCounter) {
			_, finished := store.Finish(ctx, id, assist.Failed, err.Error())
			err = errors.Join(err, finished)
		}
		s.requestError(w, r, err)
		return
	}
	s.Log.InfoContext(ctx, "approved an assistant's request", "user", u.ticket.Username, "assistant", q.Assistant, "person", q.Person,
		"action", requestTitle(&q), "cluster", strings.Join(q.Clusters, ", "))
	s.approvers.Store(q.ID, approval{u: user{session: u.session, ticket: u.ticket}, secrets: secrets})
	s.noteAssistant(ctx, &assist.Grant{Person: q.Person, Name: q.Assistant}, "assistant's request approved", "", false,
		map[string]string{"action": q.Action, "request": q.ID, "approver": u.ticket.Username})
	if q, err = s.act(ctx, store, &q, u, true); err != nil {
		s.requestError(w, r, err)
		return
	}
	view := s.viewRequest(&q)
	if token, ok := s.minted.LoadAndDelete(q.ID); ok {
		if text, is := token.(string); is {
			view.Once = text
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) refuseRequest(w http.ResponseWriter, r *http.Request, u user) {
	var req decisionRequest
	if !readJSON(w, r, &req) {
		return
	}
	store, q, ok := s.seenRequest(w, r, u)
	if !ok {
		return
	}
	s.endRequest(w, r, store, q.ID, assist.Refused, u.ticket.Username, req.Note)
}

func (s *Server) handleWithdraw(w http.ResponseWriter, r *http.Request, u user) {
	store, q, ok := s.seenRequest(w, r, u)
	if !ok {
		return
	}
	if q.Person != person(u) {
		writeError(w, http.StatusForbidden, "only "+q.Person+" withdraws this")
		return
	}
	s.endRequest(w, r, store, q.ID, assist.Withdrawn, u.ticket.Username, "")
}

func (s *Server) endRequest(w http.ResponseWriter, r *http.Request, store *assist.Store, id string, state assist.RequestState, by, note string) {
	q, err := closed(store.Close(r.Context(), id, state, by, note))
	if err != nil {
		s.requestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.viewRequest(&q))
}

func (s *Server) tellWaiting(q *assist.Request) {
	s.tell(q, "Approval waiting")
}

func (s *Server) tell(q *assist.Request, title string) {
	s.notifier.mu.Lock()
	defer s.notifier.mu.Unlock()
	kinds := make([]string, len(s.notifier.targets))
	for i, t := range s.notifier.targets {
		kinds[i] = t.Kind()
	}
	notice := s.requestNotice(q, title)
	if !s.notifier.looked && len(kinds) == 0 {
		s.notifier.held = append(s.notifier.held, notice)
		return
	}
	s.queueNotice(&notice, kinds)
}

func (s *Server) requestNotice(q *assist.Request, title string) notify.Notice {
	notice := notify.Notice{
		Key: "request/" + q.ID, Severity: notify.Warning, Title: title,
		Text: q.Assistant + ": " + requestTitle(q), Link: s.notifyLink(approvalsPage + "/" + q.ID), At: s.now(),
	}
	if len(q.Clusters) > 0 {
		notice.Cluster = q.Clusters[0]
	}
	return notice
}

func (s *Server) queueNotice(notice *notify.Notice, kinds []string) {
	n := &s.notifier
	if !n.loaded {
		n.state = s.loadNotifyState()
		n.loaded = true
	}
	n.state.enqueue([]notify.Notice{*notice}, kinds, s.now())
}
