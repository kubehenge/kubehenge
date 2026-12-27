package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const trustedAction = "change_trusted_settings"

// previewCreate runs every check of creating a cluster, and refuses one that asks for more than
// creating it and trusting what it names.
func (s *Server) previewCreate(ctx context.Context, u user, action string, body []byte) (*preview, []string, *previewRefusal) {
	var req createRequest
	if no := readSettings(body, &req); no != nil {
		return nil, nil, no
	}
	if len(req.BackupKey) > 0 {
		return nil, nil, &previewRefusal{Status: http.StatusUnprocessableEntity, Message: errNeedsSecret.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	var planned plannedCluster
	no := ask(context.WithValue(ctx, nodesReadKey{}, &nodesRead{}), nil, func(w http.ResponseWriter, r *http.Request) bool {
		if s.refuseCreate(w, r, u) {
			return false
		}
		var ok bool
		if planned, ok = s.prepareCreate(w, r, u, &req); !ok {
			return false
		}
		key := client.ObjectKeyFromObject(planned.c)
		switch err := u.kube.Get(r.Context(), key, &clusterv1.Cluster{}); {
		case err == nil:
			writeError(w, http.StatusConflict, "cluster "+key.String()+" already exists")
			return false
		case !apierrors.IsNotFound(err):
			s.kubeError(w, r, err)
			return false
		}
		_, ok = s.dryCreate(w, r, u, planned.c.DeepCopy())
		return ok
	})
	if no != nil {
		return nil, nil, no
	}
	c, class := planned.c, planned.class
	name := c.Namespace + "/" + c.Name
	p := &preview{}
	p.read(kindClusterClass, class)
	p.touch(kindCluster, name)
	for _, change := range assist.Classify(nil, c, class, s.siteMirrors()...) {
		// A cluster that is not there yet has no tool to add a trusted setting with, so its one
		// request holds them too, under both switches.
		switch {
		case change.Action == trustedAction:
			p.also = []string{trustedAction}
		case change.Action != action:
			return nil, nil, &previewRefusal{Status: http.StatusConflict, Message: "this is " + change.Action + ": call that tool"}
		}
		// The ranges have rows of their own below, with their values.
		if !strings.HasSuffix(change.Field, ".cidrBlocks") {
			p.change(change.Field, change.Old, change.New)
		}
		if change.Weaker {
			p.note(warnGuardWeaker, change.Field+" is weaker")
		}
	}
	p.change("version", "", req.Version)
	p.change("control planes", "", nodesOf(c, class, "controlPlaneMachine", strconv.Itoa(int(req.ControlPlaneReplicas))))
	workers := strconv.Itoa(int(req.WorkerReplicas))
	if a := req.WorkerAutoscaling; a != nil {
		workers = fmt.Sprintf("%d to %d", a.Min, a.Max)
	}
	p.change("workers", "", nodesOf(c, class, "workerMachine", workers))
	for _, variable := range []string{
		provisioner.TalosVersionVariable, "controlPlaneEndpoint", settingNetwork, "storage", provisioner.StorageClassesVariable, "backups",
	} {
		if raw, ok := req.Variables[variable]; ok {
			p.values(variable, raw)
		}
	}
	for _, r := range []struct {
		name   string
		blocks []string
	}{{"pod range", c.Spec.ClusterNetwork.Pods.CIDRBlocks}, {"service range", c.Spec.ClusterNetwork.Services.CIDRBlocks}} {
		if len(r.blocks) > 0 {
			p.change(r.name, "", strings.Join(r.blocks, ", "))
		}
	}
	// The one secret a create takes: the access key of its backup target, where none is stored.
	var secrets []string
	if targets, err := provisioner.BackupTargetsInUse(c); err == nil && len(targets) > 0 &&
		!sharedBackupKeys(ctx, s.currentKube(), []string{c.Namespace})[c.Namespace] {
		secrets = secretNames("backups.target")
	}
	p, no = p.done()
	return p, secrets, no
}

// values adds a variable of a new cluster as rows of plain values, one per setting. The network's
// settings go by their own names.
func (p *preview) values(name string, raw []byte) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return
	}
	var add func(string, any)
	add = func(name string, v any) {
		m, ok := v.(map[string]any)
		if !ok {
			p.change(name, "", plainValue(v))
			return
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if name == settingNetwork {
				add(k, m[k])
			} else {
				add(name+"."+k, m[k])
			}
		}
	}
	add(name, v)
}

// plainValue is a value without JSON's quotes and brackets.
func plainValue(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "on"
		}
		return "off"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		parts := make([]string, len(x))
		for i, part := range x {
			parts[i] = plainValue(part)
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		parts := []string{}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			parts = append(parts, k+" "+plainValue(x[k]))
		}
		return "(" + strings.Join(parts, ", ") + ")"
	}
	return fmt.Sprint(v)
}

// previewSpec previews creating a cluster from an exported spec: the preview of creating it by
// hand, with the Secrets it brings. It asks for the offline key where only that can open them.
func (s *Server) previewSpec(ctx context.Context, u user, action string, body []byte) (*preview, []string, *previewRefusal) {
	var in specUpload
	if no := readSettings(body, &in); no != nil {
		return nil, nil, no
	}
	if in.Identity != "" || len(in.Opened) > 0 || len(in.BackupKey) > 0 {
		return nil, nil, &previewRefusal{Status: http.StatusUnprocessableEntity, Message: errNeedsSecret.Error()}
	}
	if no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool { return !s.refuseCreate(w, r, u) }); no != nil {
		return nil, nil, no
	}
	var plan *specPlan
	if no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) (ok bool) {
		plan, ok = s.planSpec(w, r, u, &in)
		return ok
	}); no != nil {
		return nil, nil, no
	}
	needsKey := len(plan.lost) > 0 && !in.WithoutSecrets
	if needsKey {
		if no := plan.refusal(); no != nil {
			return nil, nil, no
		}
	}
	create, err := json.Marshal(createRequestOf(plan.spec))
	if err != nil {
		return nil, nil, &previewRefusal{Status: http.StatusInternalServerError, Message: err.Error()}
	}
	p, secrets, no := s.previewCreate(ctx, u, action, create)
	if no != nil {
		return nil, nil, no
	}
	var restored []string
	if in.WithoutSecrets {
		for _, sec := range plan.restore {
			restored = append(restored, sec.Name)
		}
		for i := range plan.lost {
			p.note(warnNotRestored, "Not restored: "+plan.leftOut(i))
		}
	} else {
		for i := range plan.secrets {
			restored = append(restored, plan.secrets[i].Name)
		}
	}
	for _, skipped := range plan.skipped {
		p.note(warnNotRestored, "Not restored: "+skipped)
	}
	// A Secret that exists is left as it is, so it is kept and not restored.
	added := slices.DeleteFunc(slices.Clone(restored), func(name string) bool {
		key := client.ObjectKey{Namespace: plan.spec.Namespace, Name: name}
		exists := s.currentKube().Get(ctx, key, &corev1.Secret{}) == nil
		if exists {
			p.keep("Secret", name)
		}
		return exists
	})
	if len(added) > 0 {
		p.change("restored Secrets", "", strings.Join(added, ", "))
	}
	// The spec brings the backup target's key with it, so none is asked for.
	if slices.Contains(restored, provisioner.CredentialName(plan.spec.Name, "backup")) {
		secrets = nil
	}
	if needsKey {
		secrets = append(secrets, cardIdentity)
	}
	return p, secrets, nil
}

// refusal is why no offline key on the card would restore every Secret, or nil where one may.
// Rights the reader lacks answer as forbidden, so that the card says so before an approval.
func (p *specPlan) refusal() *previewRefusal {
	lost := make([]string, len(p.lost))
	status := 0
	for i, n := range p.lost {
		lost[i] = n.String()
		switch {
		case errors.Is(n.why, errOpeningTakes):
			status = http.StatusForbidden
		case !n.wantsKey() && status == 0:
			status = http.StatusUnprocessableEntity
		}
	}
	why := "cannot restore " + strings.Join(lost, ", ")
	switch status {
	case 0:
		return nil
	case http.StatusUnprocessableEntity:
		why += ". Send withoutSecrets to create the cluster without them. Ask the person before you do"
	}
	return &previewRefusal{Status: status, Message: why}
}

// wrongKey is why the offline key typed on the card opens not every Secret that needs one.
func (s *Server) wrongKey(ctx context.Context, u user, q *assist.Request, identity string) string {
	rep, err := replayOfRequest(q)
	if identity == "" || err != nil || rep.Route != routeCreateFromSpec {
		return ""
	}
	var in specUpload
	if json.Unmarshal(rep.Body, &in) != nil {
		return ""
	}
	in.Identity = identity
	var plan *specPlan
	if no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) (ok bool) {
		plan, ok = s.planSpec(w, r, u, &in)
		return ok
	}); no != nil {
		return no.Message
	}
	for _, n := range plan.lost {
		if n.wantsKey() {
			return "the offline key does not open " + n.String()
		}
	}
	return ""
}

// createdBySpec is the request a spec stands for, so that its card reads as one made by hand.
func createdBySpec(body []byte) []byte {
	var in specUpload
	if json.Unmarshal(body, &in) != nil {
		return body
	}
	c, err := provisioner.ParseClusterSpec([]byte(in.Spec))
	if err != nil {
		return body
	}
	create, err := json.Marshal(createRequestOf(c))
	if err != nil {
		return body
	}
	return create
}

// nodesOf is how many machines of which size.
func nodesOf(c *clusterv1.Cluster, class *clusterv1.ClusterClass, variable, count string) string {
	m, err := provisioner.MachineOf(c, class, variable)
	if err != nil {
		// A class without this size leaves it to its templates.
		return count
	}
	return fmt.Sprintf("%s x %d vCPU, %d MiB, %d GiB", count, m.Cores, m.MemoryMiB, m.DiskGiB)
}
