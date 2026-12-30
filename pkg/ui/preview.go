package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	kindCluster = "Cluster"
	kindMachine = "Machine"
)

const (
	warnCordoned    = "cordoned"
	warnEveryWorker = "every-worker"
	warnFindings    = "unaccepted-findings"
	warnGuardWeaker = "guard-weaker"
	warnAllRights   = "all-rights"
	warnRolls       = "replaces-nodes"
	warnSharedKey   = "shared-key"
	warnUnhealthy   = "unhealthy"
	warnNoBackup    = "no-backup"
	warnUnread      = "unread"
	warnSignsOut    = "signs-out"
	warnMoves       = "moves"
	warnSetup       = "setup-check"
	warnCovered     = "covered"
	warnOtherData   = "other-cluster-data"
	warnPlan        = "plan"
	warnNotRestored = "not-restored"
	warnCISOff      = "cis-off"
)

// preview is what an action would touch, read without changing anything.
type preview struct {
	Read     []previewObject  `json:"read"`
	Touched  []previewItem    `json:"touched"`
	Lost     []previewItem    `json:"lost,omitempty"`
	Kept     []previewItem    `json:"kept,omitempty"`
	Changes  []previewChange  `json:"changes,omitempty"`
	Warnings []previewWarning `json:"warnings,omitempty"`
	// ControlPlane says a replaced machine is a control-plane node.
	ControlPlane bool `json:"controlPlane,omitempty"`
	// Effect is what a change does to the machines, and the numbers how many, where the plan knows.
	Effect    string `json:"effect,omitempty"`
	Replaced  int    `json:"replaced,omitempty"`
	Added     int    `json:"added,omitempty"`
	Removed   int    `json:"removed,omitempty"`
	err       error
	oneWorker bool
	// also are the other actions the change takes, each under its own switch.
	also []string
	// generation is a changed cluster's, which the change is sent with.
	generation int64
}

// previewObject is one object the preview read, as it was then.
type previewObject struct {
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	UID             string `json:"uid,omitempty"`
	ResourceVersion string `json:"resourceVersion"`
}

type previewItem struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type previewChange struct {
	Name string `json:"name"`
	Old  string `json:"old,omitempty"`
	New  string `json:"new,omitempty"`
}

type previewWarning struct {
	Code  string `json:"code"`
	Text  string `json:"text"`
	Stops bool   `json:"stops,omitempty"`
}

// previewRefusal is the answer the action's own handler would give.
type previewRefusal struct {
	Status  int
	Message string
}

func (p *preview) read(kind string, o client.Object) {
	name := o.GetName()
	if ns := o.GetNamespace(); ns != "" {
		name = ns + "/" + name
	}
	p.readAt(previewObject{Kind: kind, Name: name, UID: string(o.GetUID()), ResourceVersion: p.versionOf(o)})
}

// steeringAnnotations are the marks that change what a change does without moving the generation.
var steeringAnnotations = []string{
	clusterv1.PausedAnnotation, clusterv1.RemediateMachineAnnotation, clusterv1.DeleteMachineAnnotation,
	assist.ReadOnlyAnnotation, provisioner.AbandonAnnotation, provisioner.AcknowledgedAnnotation,
	provisioner.AllowDeletionAnnotation, provisioner.ApplyAddonChangesAnnotation, provisioner.AutomaticRestoreAnnotation,
	provisioner.EtcdDefragRequestAnnotation, provisioner.EtcdRestoreAnnotation, provisioner.EtcdSnapshotRequestAnnotation,
	provisioner.ForgetAnnotation, provisioner.HoldAnnotation, provisioner.SilenceAnnotation,
	provisioner.TalosUpgradeFailedAnnotation,
}

// versionOf moves with what decides a change, not with the status a controller writes.
func (p *preview) versionOf(o client.Object) string {
	if u, ok := o.(*unstructured.Unstructured); ok {
		// Velero's kinds have no status subresource, so their generation moves with every write.
		phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
		return p.hash(u.GetKind(), []any{u.Object["spec"], phase})
	}
	if o.GetGeneration() == 0 {
		return o.GetResourceVersion()
	}
	marks := map[string]string{}
	for _, name := range steeringAnnotations {
		if value, ok := o.GetAnnotations()[name]; ok {
			marks[name] = value
		}
	}
	return fmt.Sprintf("generation %d %s", o.GetGeneration(), p.hash(o.GetName(), marks))
}

func (p *preview) hash(what string, value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		p.err = errors.Join(p.err, fmt.Errorf("%s: %w", what, err))
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// readValue holds what Kubernetes does not version, such as a template, by a digest of itself.
func (p *preview) readValue(kind, name string, value any) {
	p.readAt(previewObject{Kind: kind, Name: name, ResourceVersion: p.hash(kind+" "+name, value)})
}

func (p *preview) readAt(o previewObject) {
	if o.ResourceVersion == "" {
		p.err = errors.Join(p.err, fmt.Errorf("%s %s has no version", o.Kind, o.Name))
	}
	p.Read = append(p.Read, o)
}

func (p *preview) touch(kind, name string) {
	p.Touched = append(p.Touched, previewItem{Kind: kind, Name: name})
}

func (p *preview) lose(kind, name string) {
	p.touch(kind, name)
	p.Lost = append(p.Lost, previewItem{Kind: kind, Name: name})
}

func (p *preview) keep(kind, name string) {
	p.Kept = append(p.Kept, previewItem{Kind: kind, Name: name})
}

func (p *preview) change(name, was, is string) {
	p.Changes = append(p.Changes, previewChange{Name: name, Old: was, New: is})
}

func (p *preview) stop(code, text string) {
	p.Warnings = append(p.Warnings, previewWarning{Code: code, Text: text, Stops: true})
}

func (p *preview) note(code, text string) {
	p.Warnings = append(p.Warnings, previewWarning{Code: code, Text: text})
}

// admitted notes what admission warned of and the preview does not say yet.
func (p *preview) admitted(warnings []string) {
	for _, text := range warnings {
		if !slices.ContainsFunc(p.Warnings, func(w previewWarning) bool { return w.Text == text }) {
			p.note(warnPlan, text)
		}
	}
}

func (p *preview) done() (*preview, *previewRefusal) {
	if p.err != nil {
		return nil, &previewRefusal{Status: http.StatusConflict, Message: p.err.Error()}
	}
	return p, nil
}

// answer keeps what a handler's check writes.
type answer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *answer) Header() http.Header         { return a.header }
func (a *answer) WriteHeader(status int)      { a.status = status }
func (a *answer) Write(b []byte) (int, error) { return a.body.Write(b) } //nolint:wrapcheck // a buffer never fails

// ask runs a handler's check as the handler would, and returns the previewRefusal it wrote, if any.
func ask(ctx context.Context, path map[string]string, check func(http.ResponseWriter, *http.Request) bool) *previewRefusal {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody)
	if err != nil {
		return &previewRefusal{Status: http.StatusInternalServerError, Message: err.Error()}
	}
	for name, value := range path {
		r.SetPathValue(name, value)
	}
	a := &answer{header: http.Header{}}
	if check(a, r) {
		return nil
	}
	said := struct {
		Error string `json:"error"`
	}{}
	if err := json.Unmarshal(a.body.Bytes(), &said); err != nil {
		said.Error = http.StatusText(a.status)
	}
	return &previewRefusal{Status: a.status, Message: said.Error}
}

// failed is the previewRefusal for a read of the management cluster that failed.
func (s *Server) failed(ctx context.Context, err error) *previewRefusal {
	return ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		s.kubeError(w, r, err)
		return false
	})
}

func clusterPath(key client.ObjectKey) map[string]string {
	return map[string]string{"namespace": key.Namespace, "name": key.Name}
}

// previewCluster adds a cluster the action touches, and warns while it is unhealthy.
func (s *Server) previewCluster(ctx context.Context, u user, p *preview, c *clusterv1.Cluster) {
	name := c.Namespace + "/" + c.Name
	p.read(kindCluster, c)
	p.touch(kindCluster, name)
	if v := s.readHealth(ctx, u.kube, c, u.namespaces).Verdict; v == verdictDegraded || v == verdictUnreachable {
		p.note(warnUnhealthy, name+" "+v)
	}
}

// previewOn runs a check that yields a cluster, and starts a preview from it.
func (s *Server) previewOn(ctx context.Context, u user, path map[string]string,
	check func(http.ResponseWriter, *http.Request) (*clusterv1.Cluster, bool),
) (*preview, *clusterv1.Cluster, *previewRefusal) {
	var c *clusterv1.Cluster
	no := ask(ctx, path, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		c, ok = check(w, r)
		return ok
	})
	if no != nil {
		return nil, nil, no
	}
	p := &preview{}
	s.previewCluster(ctx, u, p, c)
	return p, c, nil
}
