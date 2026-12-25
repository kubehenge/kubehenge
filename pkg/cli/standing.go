package cli

import (
	"slices"
	"time"
)

// Where a cluster stands, as the interface's Health page ranks it. The ranking is web/src/fleet.tsx's
// standing(), and both run web/src/standing.cases.json.
const (
	groupHealthy = "healthy"
	groupRunning = "running"
	groupNeeds   = "needs"

	phaseFailed        = "Failed"
	topologyReconciled = "TopologyReconciled"
	verdictUnreachable = "unreachable"

	// provisioningGrace is how long a cluster that is not available yet counts as coming up.
	provisioningGrace = time.Hour
)

type standing struct {
	Group   string `json:"group"`
	Verdict string `json:"verdict"`
}

type clusterCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type clusterReplicas struct {
	Desired   int32 `json:"desired"`
	Ready     int32 `json:"ready"`
	Available int32 `json:"available"`
	UpToDate  int32 `json:"upToDate"`
}

type clusterMachine struct {
	Phase string `json:"phase"`
	Ready bool   `json:"ready"`
}

type clusterDeletion struct {
	Abandoned *time.Time `json:"abandoned"`
}

type clusterTalos struct {
	Upgrading string `json:"upgrading"`
	Failed    string `json:"failed"`
}

// clusterState is the part of the interface's cluster answer that standing reads.
type clusterState struct {
	Created         time.Time          `json:"created"`
	Deleting        bool               `json:"deleting"`
	Phase           string             `json:"phase"`
	Available       bool               `json:"available"`
	Conditions      []clusterCondition `json:"conditions"`
	Deletion        *clusterDeletion   `json:"deletion"`
	ControlPlane    clusterReplicas    `json:"controlPlane"`
	Workers         clusterReplicas    `json:"workers"`
	Talos           *clusterTalos      `json:"talos"`
	Machines        []clusterMachine   `json:"machines"`
	ControllerError string             `json:"controllerError"`
	Stalled         string             `json:"stalled"`
}

func (c *clusterState) condition(typ string) *clusterCondition {
	for i := range c.Conditions {
		if c.Conditions[i].Type == typ && c.Conditions[i].Status == conditionTrue {
			return &c.Conditions[i]
		}
	}
	return nil
}

func (r clusterReplicas) steady() bool {
	return r.Ready == r.Desired && r.Available == r.Desired && r.UpToDate == r.Desired
}

func needs(verdict string) standing  { return standing{groupNeeds, verdict} }
func moving(verdict string) standing { return standing{groupRunning, verdict} }

// standingOf sums up a cluster from its own answer first, then, for one that says nothing is wrong
// or under way, from what its health page found.
func standingOf(c *clusterState, h *healthAnswer, now time.Time) standing {
	if c.Deleting {
		if (c.Deletion == nil || c.Deletion.Abandoned == nil) && c.condition("DeletionStalled") != nil {
			return needs("Deletion stalled")
		}
		return moving("Deleting")
	}
	if s, ok := failure(c); ok {
		return s
	}
	if s, ok := templateWait(c); ok {
		return s
	}
	if !c.Available {
		return comingUp(c, now)
	}
	if s, ok := underWay(c); ok {
		return s
	}
	if s, ok := finding(h); ok {
		return s
	}
	return standing{groupHealthy, "Available"}
}

func failure(c *clusterState) (standing, bool) {
	switch {
	case c.Phase == phaseFailed:
		return needs(phaseFailed), true
	case c.Talos != nil && c.Talos.Failed != "":
		return needs("Upgrade failed"), true
	case slices.ContainsFunc(c.Machines, func(m clusterMachine) bool {
		return m.Phase == phaseFailed
	}):
		return needs("Degraded"), true
	case c.ControllerError != "":
		return needs("Error"), true
	case c.Stalled != "":
		return needs("Stuck"), true
	}
	return standing{}, false
}

func templateWait(c *clusterState) (standing, bool) {
	cond := c.condition("TemplateMissing")
	switch {
	case cond == nil:
		return standing{}, false
	case cond.Reason == phaseFailed:
		return needs("Template failed"), true
	case cond.Reason == "Building":
		return moving("Building"), true
	}
	return moving("Waiting"), true
}

// comingUp is how far a cluster that is not available yet is.
func comingUp(c *clusterState, now time.Time) standing {
	switch {
	case slices.ContainsFunc(c.Conditions, func(x clusterCondition) bool {
		return x.Type == topologyReconciled && x.Reason == "ClusterClassNotReconciled"
	}):
		return moving("Waiting")
	case now.Sub(c.Created) < provisioningGrace:
		return moving("Creating")
	}
	return needs("Not available")
}

func underWay(c *clusterState) (standing, bool) {
	if c.Talos != nil && c.Talos.Upgrading != "" {
		return moving("Upgrading"), true
	}
	if hold := c.condition("UpgradeHeld"); hold != nil {
		if hold.Reason == "TalosUpgrade" {
			return moving("Upgrading"), true
		}
		return needs("Upgrade held"), true
	}
	if c.condition("AddonConflict") != nil {
		return needs("Add-on conflict"), true
	}
	if w := c.condition("AddonsWaiting"); w != nil && w.Reason == "VolumeMissing" {
		return needs("Waiting"), true
	}
	for _, x := range c.Conditions {
		if x.Type != topologyReconciled || x.Status == conditionTrue {
			continue
		}
		if x.Reason == "ClusterUpgrading" {
			return moving("Upgrading"), true
		}
		return moving("Updating"), true
	}
	if !c.ControlPlane.steady() || !c.Workers.steady() || slices.ContainsFunc(c.Machines, func(m clusterMachine) bool {
		return !m.Ready
	}) {
		return moving("Updating"), true
	}
	return standing{}, false
}

// finding is the worst its health page found in a cluster, if it found anything. A workload's pods
// say nothing of the cluster itself.
func finding(h *healthAnswer) (standing, bool) {
	if h == nil {
		return standing{}, false
	}
	if h.Verdict == verdictUnreachable {
		return needs("Unreachable"), true
	}
	for _, a := range h.Attention {
		if a.Section == "pods" {
			continue
		}
		if a.Severity == "progress" {
			return moving("Updating"), true
		}
		return needs("Degraded"), true
	}
	return standing{}, false
}
