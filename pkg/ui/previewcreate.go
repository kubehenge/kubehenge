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
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const trustedAction = "change_trusted_settings"

func (s *Server) previewCreate(ctx context.Context, u user, action string, body []byte) (*preview, []string, *previewRefusal) {
	var req createRequest
	if no := readSettings(body, &req); no != nil {
		return nil, nil, no
	}
	if len(req.BackupKey) > 0 {
		return nil, nil, &previewRefusal{Status: http.StatusUnprocessableEntity, Message: errNeedsSecret.Error()}
	}
	return s.previewRequest(ctx, u, action, &req)
}

func (s *Server) previewRequest(ctx context.Context, u user, action string, req *createRequest) (*preview, []string, *previewRefusal) {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	planned, warned, no := s.triedCreate(ctx, u, req)
	if no != nil {
		return nil, nil, no
	}
	c, class := planned.c, planned.class
	name := c.Namespace + "/" + c.Name
	p := &preview{}
	p.read(kindClusterClass, class)
	p.touch(kindCluster, name)
	for _, change := range assist.Classify(nil, c, class, s.siteMirrors()...) {
		switch {
		case change.Action == trustedAction:
			p.also = []string{trustedAction}
		case change.Action != action:
			return nil, nil, &previewRefusal{Status: http.StatusConflict, Message: "this is " + change.Action + ": call that tool"}
		}
		if !strings.HasSuffix(change.Field, ".cidrBlocks") {
			p.change(change.Field, change.Old, change.New)
		}
		if change.Weaker {
			p.note(warnGuardWeaker, change.Field+" is weaker")
		}
	}
	if backupsOf(c).SharedCredential {
		p.note(warnSharedKey, "The cluster's administrators can read this backup target's key.")
	}
	p.change("version", "", req.Version)
	p.change("control planes", "", nodesOf(c, class, "controlPlaneMachine", strconv.Itoa(int(req.ControlPlaneReplicas)),
		c.Spec.Topology.ControlPlane.Variables.Overrides...))
	p.workers(c, class)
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
	p.admitted(warned)
	p, no = p.done()
	return p, s.askedSecrets(ctx, c), no
}

func (s *Server) triedCreate(ctx context.Context, u user, req *createRequest) (plannedCluster, []string, *previewRefusal) {
	var planned plannedCluster
	var warned []string
	no := ask(context.WithValue(ctx, nodesReadKey{}, &nodesRead{}), nil, func(w http.ResponseWriter, r *http.Request) bool {
		if s.refuseCreate(w, r, u) {
			return false
		}
		var ok bool
		if planned, ok = s.prepareCreate(w, r, u, req); !ok {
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
		c := planned.c.DeepCopy()
		markBrought(c, req.brought)
		warned, ok = s.dryCreate(w, r, u, c)
		return ok
	})
	return planned, warned, no
}

func (s *Server) askedSecrets(ctx context.Context, c *clusterv1.Cluster) []string {
	targets, err := provisioner.BackupTargetsInUse(c)
	targets = slices.DeleteFunc(targets, func(t string) bool { return t == provisioner.ServicesTargetName })
	if err != nil || len(targets) == 0 || backupsOf(c).SharedCredential {
		return nil
	}
	snapshots, err := provisioner.EtcdSnapshotsOf(c)
	if err != nil || !backupsOf(c).Enabled && !snapshots.DistributionUpload &&
		s.targetKeys(ctx)[targets[0]] {
		return nil
	}
	return secretNames("backups.target")
}

func (p *preview) workers(c *clusterv1.Cluster, class *clusterv1.ClusterClass) {
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		md := &c.Spec.Topology.Workers.MachineDeployments[i]
		row, count := "workers", strconv.Itoa(int(ptr.Deref(md.Replicas, 0)))
		if md.Name != provisioner.DefaultPool {
			row += " in pool " + md.Name
		}
		if a := autoscalingOf(md.Metadata.Annotations); a != nil {
			count = fmt.Sprintf("%d to %d", a.Min, a.Max)
		}
		p.change(row, "", nodesOf(c, class, "workerMachine", count, md.Variables.Overrides...))
	}
}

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

func plainValue(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "on"
		}
		return switchedOff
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
	plan, no := s.askedPlan(ctx, u, &in)
	if no != nil {
		return nil, nil, no
	}
	needsKey := len(plan.lost) > 0 && !in.WithoutSecrets
	if needsKey {
		if refused := plan.refusal(); refused != nil {
			return nil, nil, refused
		}
	}
	restored := plan.restored(&in)
	create := createRequestOf(plan.spec)
	create.brought = restored
	p, secrets, no := s.previewRequest(ctx, u, action, &create)
	if no != nil {
		return nil, nil, no
	}
	if in.WithoutSecrets {
		for i := range plan.lost {
			p.note(warnNotRestored, "Not restored: "+plan.leftOut(i))
		}
	}
	for _, skipped := range plan.skipped {
		p.note(warnNotRestored, "Not restored: "+skipped)
	}
	s.previewRestored(ctx, p, plan.spec.Namespace, restored)
	if slices.Contains(restored, provisioner.CredentialName(plan.spec.Name, "backup")) {
		secrets = nil
	}
	if needsKey {
		secrets = append(secrets, cardIdentity)
	}
	return p, secrets, nil
}

func (s *Server) askedPlan(ctx context.Context, u user, in *specUpload) (*specPlan, *previewRefusal) {
	var plan *specPlan
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		plan, ok = s.planSpec(w, r, u, in)
		return ok
	})
	return plan, no
}

func (p *specPlan) restored(in *specUpload) []string {
	var names []string
	if in.WithoutSecrets {
		for _, sec := range p.restore {
			names = append(names, sec.Name)
		}
		return names
	}
	for i := range p.secrets {
		names = append(names, p.secrets[i].Name)
	}
	return names
}

func (s *Server) previewRestored(ctx context.Context, p *preview, namespace string, restored []string) {
	added := slices.DeleteFunc(slices.Clone(restored), func(name string) bool {
		key := client.ObjectKey{Namespace: namespace, Name: name}
		exists := s.currentKube().Get(ctx, key, &corev1.Secret{}) == nil
		if exists {
			p.keep("Secret", name)
		}
		return exists
	})
	if len(added) > 0 {
		p.change("restored Secrets", "", strings.Join(added, ", "))
	}
}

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
	plan, no := s.askedPlan(ctx, u, &in)
	if no != nil {
		return no.Message
	}
	for _, n := range plan.lost {
		if n.wantsKey() {
			return "the offline key does not open " + n.String()
		}
	}
	return ""
}

func createdBySpec(body []byte) []byte {
	var in specUpload
	if json.Unmarshal(body, &in) != nil {
		return body
	}
	c, err := provisioner.ParseClusterSpec([]byte(in.Spec))
	if err != nil {
		return body
	}
	create := createRequestOf(c)
	raw, err := json.Marshal(create)
	var fields map[string]any
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		return body
	}
	delete(fields, "workerReplicas")
	if raw, err = json.Marshal(fields); err != nil {
		return body
	}
	return raw
}

func nodesOf(c *clusterv1.Cluster, class *clusterv1.ClusterClass, variable, count string, overrides ...clusterv1.ClusterVariable) string {
	m, err := provisioner.MachineOf(c, class, variable, overrides...)
	if err != nil {
		return count
	}
	return fmt.Sprintf("%s x %d vCPU, %d MiB, %d GiB", count, m.Cores, m.MemoryMiB, m.DiskGiB)
}
