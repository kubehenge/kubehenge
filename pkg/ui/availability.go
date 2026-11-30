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

	actionScale        = "scale"
	actionUpgrade      = "upgrade"
	actionPause        = "pause"
	actionResume       = "resume"
	actionDelete       = "delete"
	actionEtcdSnapshot = "etcdSnapshot"
	actionEtcdRestore  = "etcdRestore"
	actionEtcdDefrag   = "etcdDefrag"
)

const (
	noManagement = "No management cluster"
	beingDeleted = "Being deleted"
)

// applianceBlocks are the appliance's actions that cannot start now. Every one of them waits for the
// job slot, which Holding reads the way Idle does, and those on the management cluster wait for it
// to exist.
func (s *Server) applianceBlocks(ready bool) map[string]string {
	b := map[string]string{}
	a := s.Appliance
	if a == nil {
		return b
	}
	busy := a.Holding()
	for _, action := range []string{actionApply, actionRemove, actionTemplate, actionManagementUpgrade, actionApplianceUpgrade} {
		switch {
		case busy != "":
			b[action] = busy
		case action != actionApply && action != actionApplianceUpgrade && !ready:
			b[action] = noManagement
		}
	}
	return b
}

// clusterBlocks are a cluster's actions that cannot start now, from the refusals the write
// handlers answer with.
func clusterBlocks(c *clusterv1.Cluster) map[string]string {
	b := map[string]string{}
	if !c.DeletionTimestamp.IsZero() {
		for _, action := range []string{actionScale, actionUpgrade, actionPause, actionResume, actionDelete, actionEtcdSnapshot, actionEtcdRestore, actionEtcdDefrag} {
			b[action] = beingDeleted
		}
		return b
	}
	for action, refusal := range map[string]func(*clusterv1.Cluster) string{
		actionEtcdSnapshot: snapshotRefusal, actionEtcdRestore: restoreRefusal, actionEtcdDefrag: defragRefusal,
	} {
		if why := refusal(c); why != "" {
			b[action] = capitalised(why)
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
