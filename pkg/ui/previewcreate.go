package ui

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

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
		p.change(change.Field, change.Old, change.New)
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
		provisioner.TalosVersionVariable, "controlPlaneEndpoint", settingNetwork, "storage", provisioner.StorageClassesVariable,
	} {
		if raw, ok := req.Variables[variable]; ok {
			p.change(variable, "", string(raw))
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

// nodesOf is how many machines of which size.
func nodesOf(c *clusterv1.Cluster, class *clusterv1.ClusterClass, variable, count string) string {
	m, err := provisioner.MachineOf(c, class, variable)
	if err != nil {
		// A class without this size leaves it to its templates.
		return count
	}
	return fmt.Sprintf("%s x %d vCPU, %d MiB, %d GiB", count, m.Cores, m.MemoryMiB, m.DiskGiB)
}
