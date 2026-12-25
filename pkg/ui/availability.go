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

// The actions the interface offers, each as a key of the blocked maps. A map holds the actions
// whose preconditions fail now, each with its reason in a few words, so that the interface, the
// palette and the CLI refuse before anything is filled in. An action that is not in the map may
// start.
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

// block is why an action cannot start now, in a few words, and where the thing in the way can be
// seen: the page of the run that holds it, or of the administration step that clears it.
type block struct {
	Why  string `json:"why"`
	Link string `json:"link,omitempty"`
	// Fix is what to do about it, which only a refusal's sentence says.
	Fix string `json:"-"`
}

// refusal is the sentence a write handler answers a blocked action with.
func (b block) refusal() string {
	if b.Fix != "" {
		return b.Why + ". " + b.Fix
	}
	return b.Why
}

const (
	noManagement = "No management cluster"
	beingDeleted = "Being deleted"
	backupsOff   = "Backups off"
)

// holding is what keeps a job from starting now, named for the run that holds the job slot or the
// updater's lock, with that run's page. It is empty when nothing does.
func (s *Server) holding() block { return s.heldBy(func(*runView) bool { return true }) }

// managementHolding is holding for the runs of the management cluster alone, which keep a cluster
// from being created now: it is being applied, upgraded, restored or removed.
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

// holdingRun names a run that is under way for what it does, and links its page.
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

// runPath is the interface's page of a run.
func runPath(id string) string { return "/runs/" + id }

// applianceBlocks are the appliance's actions that cannot start now. Every one of them waits for the
// job slot and the updater's lock, which holding reads, and those on the management cluster wait for
// it to exist.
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
			b[action] = block{Why: noManagement, Link: "/administration/management"}
		}
	}
	return b
}

// clusterBlocks are a cluster's actions that cannot start now, from the refusals the write
// handlers answer with.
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
	return b
}

// changeActions are what a cluster refuses while it is being upgraded or changed, until that has
// settled: its sizes, version, pools, options and add-ons, its backups and restores, and its deletion.
var changeActions = []string{actionScale, actionUpgrade, actionAddPool, actionOptions, actionAddonChanges, actionBackUp, actionRestore, actionDelete}

// changing is the upgrade or change that has the cluster's topology rolling out now, as a block that
// links to its run. A change that has stalled is not one: it waits for someone to act on the cluster.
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

// busyClusters names the clusters that are being upgraded, changed or restored now, read fresh from
// the management cluster. A management cluster that does not answer has none to name.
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

// managementUnanswered is the reason every way in gives while the management cluster does not answer.
const managementUnanswered = "Management cluster not answering"

// createBlock is what keeps a cluster from being created now: the management cluster is being
// applied, upgraded, restored or removed, it does not answer, or no Proxmox VE node answers. It is
// the zero block when one can.
func (s *Server) createBlock(r *http.Request, u user) block {
	if b := s.managementHolding(); b.Why != "" {
		return b
	}
	if !s.managementAnswers(r.Context(), u.kube) {
		return block{Why: managementUnanswered, Link: "/administration/management"}
	}
	nodes, err := s.visibleNodes(r, u)
	if err == nil && !slices.ContainsFunc(nodes, func(n pve.Node) bool { return n.Online }) {
		return block{Why: "No Proxmox VE node reachable", Link: "/administration"}
	}
	return block{}
}

// managementAnswers tells whether the management cluster's API server answers. Any reply counts,
// a refusal included: only a failure to reach it does not.
func (s *Server) managementAnswers(ctx context.Context, kube client.Client) bool {
	if kube == nil {
		return true
	}
	var list clusterv1.ClusterClassList
	err := kube.List(ctx, &list, client.InNamespace(s.ClassNamespace), client.Limit(1))
	var status apierrors.APIStatus
	return err == nil || errors.As(err, &status)
}

// refuseCreate answers a create that createBlock keeps from starting, and returns true when it did.
func (s *Server) refuseCreate(w http.ResponseWriter, r *http.Request, u user) bool {
	b := s.createBlock(r, u)
	if b.Why != "" {
		writeError(w, http.StatusConflict, b.Why+". Try again once that has cleared")
	}
	return b.Why != ""
}

// refuseUnanswered answers what starts work on the management cluster while it does not answer, and
// returns true when it did. It says what createBlock says, so that every way in reads the same.
func (s *Server) refuseUnanswered(w http.ResponseWriter, r *http.Request, kube client.Client) bool {
	if s.managementAnswers(r.Context(), kube) {
		return false
	}
	writeError(w, http.StatusConflict, managementUnanswered+". Try again once that has cleared")
	return true
}

// whileAnswering runs next only while the management cluster answers.
func (s *Server) whileAnswering(next func(http.ResponseWriter, *http.Request, user)) func(http.ResponseWriter, *http.Request, user) {
	return func(w http.ResponseWriter, r *http.Request, u user) {
		if !s.refuseUnanswered(w, r, u.kube) {
			next(w, r, u)
		}
	}
}

// refuseWhileChanging answers a request that the cluster's upgrade or change in progress keeps from
// starting, the one reason the blocked map shows, and returns true when it did.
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

// refuse answers 409 with msg, and nothing without one.
func refuse(w http.ResponseWriter, msg string) bool {
	if msg != "" {
		writeError(w, http.StatusConflict, msg)
	}
	return msg != ""
}

// capitalised starts a refusal's sentence with a capital, as a state word.
func capitalised(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return strings.TrimSuffix(string(r), ".")
}
