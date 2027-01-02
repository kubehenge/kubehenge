package ui

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	actionApply             = "apply"
	actionRemove            = "remove"
	actionTemplate          = "template"
	actionManagementUpgrade = "managementUpgrade"
	actionApplianceUpgrade  = "applianceUpgrade"

	actionManagementSnapshot = "managementSnapshot"
	actionManagementRestore  = "managementRestore"

	actionReplace       = "replace"
	actionDeleteMachine = "deleteMachine"
	actionScale         = "scale"
	actionUpgrade       = "upgrade"
	actionPause         = "pause"
	actionResume        = "resume"
	actionDelete        = "delete"
	actionEtcdSnapshot  = "etcdSnapshot"
	actionEtcdRestore   = "etcdRestore"
	actionEtcdDefrag    = "etcdDefrag"
	actionBackUp        = "backUp"
	actionRestore       = "restore"
	actionDeleteBackup  = "deleteBackup"
	actionCreate        = "create"
	actionAddPool       = "addPool"
	actionOptions       = "options"
	actionAddonChanges  = "addonChanges"
	actionSilence       = "silence"
)

type block struct {
	Why  string `json:"why"`
	Link string `json:"link,omitempty"`
	Fix  string `json:"-"`
}

func (b block) refusal() string {
	if b.Fix != "" {
		return b.Why + ". " + b.Fix
	}
	return b.Why
}

const (
	noManagement   = "No management cluster"
	managementPage = "/administration/management"
	beingDeleted   = "Being deleted"
	backupsOff     = "Backups off"
)

func (s *Server) holding() block { return s.heldBy(func(*runView) bool { return true }) }

func (s *Server) managementHolding() block {
	b := s.heldBy(func(v *runView) bool { return v.Kind == runManagement })
	if b.Link == "" {
		return block{}
	}
	return b
}

func (s *Server) heldBy(match func(*runView) bool) block {
	runs := s.applianceRuns()
	for i := range runs {
		v := &runs[i]
		if v.State != runRunning || !match(v) {
			continue
		}
		return holdingRun(v)
	}
	if a := s.Appliance; a != nil {
		return block{Why: a.Holding()}
	}
	return block{}
}

func holdingRun(v *runView) block {
	why := v.What + " under way"
	switch {
	case v.Kind == runApplianceUpdate:
		why = "Upgrading to " + v.Release
	case v.Kind == runTemplate:
		why = "Template build under way"
	case v.Kind == runManagement && v.Action == actionRemove:
		why = "Deleting management cluster"
	case v.Kind == runManagement && v.Action == runEtcdRestore:
		why = "Restoring management cluster etcd"
	case v.Kind == runManagement && v.By == "":
		why = "Upgrading management cluster"
	case v.Kind == runManagement:
		why = "Applying management cluster"
	}
	return block{Why: why, Link: runPath(v.ID)}
}

func runPath(id string) string { return "/runs/" + id }

func (s *Server) applianceBlocks(ready bool) map[string]block {
	b := map[string]block{}
	if s.Appliance == nil {
		return b
	}
	busy := s.holding()
	for _, action := range []string{actionApply, actionRemove, actionTemplate, actionManagementUpgrade, actionApplianceUpgrade, actionManagementSnapshot, actionManagementRestore} {
		switch {
		case busy.Why != "":
			b[action] = busy
		case action != actionApply && action != actionApplianceUpgrade && !ready:
			b[action] = block{Why: noManagement, Link: managementPage}
		}
	}
	return b
}

func clusterBlocks(c *clusterv1.Cluster, now time.Time) map[string]block {
	b := map[string]block{}
	if !c.DeletionTimestamp.IsZero() {
		for _, action := range []string{actionScale, actionUpgrade, actionPause, actionResume, actionDelete, actionEtcdSnapshot, actionEtcdRestore, actionEtcdDefrag, actionBackUp, actionRestore, actionDeleteBackup, actionSilence} {
			b[action] = block{Why: beingDeleted}
		}
		return b
	}
	if moving, ok := changing(c, now); ok {
		for _, action := range changeActions {
			if action != actionUpgrade || !provisioner.UpgradeStuck(c) {
				b[action] = moving
			}
		}
	}
	if provisioner.RestoreInProgress(c) {
		b[actionResume] = block{Why: provisioner.RestoreRunning}
	}
	for action, refusal := range map[string]func(*clusterv1.Cluster) string{
		actionEtcdSnapshot: snapshotRefusal, actionEtcdRestore: restoreRefusal, actionEtcdDefrag: defragRefusal,
	} {
		if why := refusal(c); why != "" {
			b[action] = block{Why: capitalised(why)}
		}
	}
	if !backupsOf(c).Enabled {
		for _, action := range []string{actionBackUp, actionRestore, actionDeleteBackup} {
			b[action] = block{Why: backupsOff}
		}
	}
	if away := provisioner.LocationAway(c); away != "" {
		for _, action := range []string{actionScale, actionUpgrade, actionAddPool, actionOptions, actionAddonChanges, actionEtcdRestore} {
			b[action] = block{Why: capitalised(away), Link: locationsPage}
		}
	}
	return b
}

var changeActions = []string{actionScale, actionUpgrade, actionAddPool, actionOptions, actionAddonChanges, actionBackUp, actionRestore, actionDelete}

func changing(c *clusterv1.Cluster, now time.Time) (block, bool) {
	if why := provisioner.Busy(c); why != "" {
		return block{Why: why}, true
	}
	rec, recent := recentChange(c, now)
	rolling := false
	switch {
	case provisioner.UpgradeRunning(c):
		rolling = stalled(c) == ""
	case recent:
		reconciled := meta.FindStatusCondition(c.Status.Conditions, clusterv1.ClusterTopologyReconciledCondition)
		rolling = reconciled != nil && reconciled.Status == metav1.ConditionFalse && stalled(c) == ""
	}
	if !rolling {
		return block{}, false
	}
	b := block{Why: "Change under way"}
	if provisioner.UpgradeRunning(c) || rec.From != "" {
		b.Why = "Upgrading to " + c.Spec.Topology.Version
	}
	if recent {
		b.Link = runPath("change/" + clusterKey(c.Namespace, c.Name))
	}
	return b, true
}

func (s *Server) busyClusters(ctx context.Context) []string {
	kube := s.currentKube()
	if kube == nil {
		return nil
	}
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		return nil
	}
	now := s.now()
	var names []string
	for i := range list.Items {
		if _, busy := changing(&list.Items[i], now); busy {
			names = append(names, list.Items[i].Name)
		}
	}
	slices.Sort(names)
	return names
}

const managementUnanswered = "Management cluster not answering"

const locationsPage = "/administration/proxmox"

func (s *Server) createBlock(r *http.Request, u user) block {
	if b := s.managementHolding(); b.Why != "" {
		return b
	}
	if !s.managementAnswers(r.Context(), u.kube) {
		return block{Why: managementUnanswered, Link: managementPage}
	}
	if p := s.at(r.Context(), u); p.location != nil && p.location.NotReady() != "" {
		return block{Why: capitalised(p.location.NotReady()), Link: locationsPage}
	}
	nodes, err := s.visibleNodes(r, u)
	if err == nil && !slices.ContainsFunc(nodes, func(n pve.Node) bool { return n.Online }) {
		return block{Why: "No Proxmox VE node reachable", Link: "/administration/proxmox"}
	}
	return block{}
}

func (s *Server) managementAnswers(ctx context.Context, kube client.Client) bool {
	if kube == nil {
		return true
	}
	var list clusterv1.ClusterClassList
	err := kube.List(ctx, &list, client.InNamespace(s.ClassNamespace), client.Limit(1))
	var status apierrors.APIStatus
	return err == nil || errors.As(err, &status)
}

func (s *Server) refuseCreate(w http.ResponseWriter, r *http.Request, u user) bool {
	b := s.createBlock(r, u)
	if b.Why != "" {
		writeError(w, http.StatusConflict, b.Why+". Try again once that has cleared")
	}
	return b.Why != ""
}

func (s *Server) refuseUnanswered(w http.ResponseWriter, r *http.Request, kube client.Client) bool {
	if s.managementAnswers(r.Context(), kube) {
		return false
	}
	writeError(w, http.StatusConflict, managementUnanswered+". Try again once that has cleared")
	return true
}

func (s *Server) whileAnswering(next func(http.ResponseWriter, *http.Request, user)) func(http.ResponseWriter, *http.Request, user) {
	return func(w http.ResponseWriter, r *http.Request, u user) {
		if !s.refuseUnanswered(w, r, u.kube) {
			next(w, r, u)
		}
	}
}

func (s *Server) refuseWhileChanging(w http.ResponseWriter, c *clusterv1.Cluster) bool {
	b, ok := changing(c, s.now())
	switch {
	case !ok:
	case provisioner.Busy(c) != "":
		writeError(w, http.StatusConflict, provisioner.BusyRefusal(b.Why))
	default:
		writeError(w, http.StatusConflict, b.Why+". Try again once it has settled")
	}
	return ok
}

func refuse(w http.ResponseWriter, msg string) bool {
	if msg != "" {
		writeError(w, http.StatusConflict, msg)
	}
	return msg != ""
}

func capitalised(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return strings.TrimSuffix(string(r), ".")
}
