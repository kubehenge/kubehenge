package ui

import (
	"strings"
	"unicode"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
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

	actionScale        = "scale"
	actionUpgrade      = "upgrade"
	actionPause        = "pause"
	actionResume       = "resume"
	actionDelete       = "delete"
	actionEtcdSnapshot = "etcdSnapshot"
	actionEtcdRestore  = "etcdRestore"
	actionEtcdDefrag   = "etcdDefrag"
	actionBackUp       = "backUp"
	actionRestore      = "restore"
	actionDeleteBackup = "deleteBackup"
	actionCreate       = "create"
)

// block is why an action cannot start now, in a few words, and where the thing in the way can be
// seen: the page of the run that holds it, or of the administration step that clears it.
type block struct {
	Why  string `json:"why"`
	Link string `json:"link,omitempty"`
}

const (
	noManagement = "No management cluster"
	beingDeleted = "Being deleted"
	backupsOff   = "Backups off"
)

// holding is what keeps a job from starting now, named for the run that holds the job slot or the
// updater's lock, with that run's page. It is empty when nothing does.
func (s *Server) holding() block {
	runs := s.applianceRuns()
	for i := range runs {
		v := &runs[i]
		if v.State != runRunning {
			continue
		}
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
	if a := s.Appliance; a != nil {
		return block{Why: a.Holding()}
	}
	return block{}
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
func clusterBlocks(c *clusterv1.Cluster) map[string]block {
	b := map[string]block{}
	if !c.DeletionTimestamp.IsZero() {
		for _, action := range []string{actionScale, actionUpgrade, actionPause, actionResume, actionDelete, actionEtcdSnapshot, actionEtcdRestore, actionEtcdDefrag, actionBackUp, actionRestore, actionDeleteBackup} {
			b[action] = block{Why: beingDeleted}
		}
		return b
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

// capitalised starts a refusal's sentence with a capital, as a state word.
func capitalised(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return strings.TrimSuffix(string(r), ".")
}
