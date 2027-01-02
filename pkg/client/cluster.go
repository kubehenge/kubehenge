package client

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	conditionTrue      = "True"
	topologyReconciled = "TopologyReconciled"
)

func ClusterPath(namespace, name string) string {
	return "/api/clusters/" + url.PathEscape(namespace) + "/" + url.PathEscape(name)
}

type Cluster struct {
	Namespace       string      `json:"namespace"`
	Name            string      `json:"name"`
	Distribution    string      `json:"distribution"`
	Version         string      `json:"version"`
	Running         string      `json:"running"`
	Hosts           []string    `json:"hosts"`
	Endpoint        string      `json:"endpoint"`
	Phase           string      `json:"phase"`
	Available       bool        `json:"available"`
	Paused          bool        `json:"paused"`
	Changing        bool        `json:"changing"`
	Deleting        bool        `json:"deleting"`
	ControlPlane    Replicas    `json:"controlPlane"`
	Workers         Replicas    `json:"workers"`
	Conditions      []Condition `json:"conditions"`
	ControllerError string      `json:"controllerError"`
	Machines        []Machine   `json:"machines"`
	Talos           *Talos      `json:"talos"`
	Deletion        *Deletion   `json:"deletion"`
	Verdict         string      `json:"-"`
	Reason          string      `json:"-"`
}

type Deletion struct {
	Waiting []provisioner.DeletionWait `json:"waiting"`
}

type Condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type Replicas struct {
	Desired   int32 `json:"desired"`
	Ready     int32 `json:"ready"`
	Available int32 `json:"available"`
	UpToDate  int32 `json:"upToDate"`
}

type Talos struct {
	Failed string `json:"failed"`
}

type Machine struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Phase   string `json:"phase"`
	Ready   bool   `json:"ready"`
	Waiting string `json:"waiting"`
}

func (r Replicas) Steady() bool {
	return r.Ready == r.Desired && r.Available == r.Desired && r.UpToDate == r.Desired
}

func (c *Cluster) Upgrading() bool {
	return slices.ContainsFunc(c.Conditions, func(l Condition) bool {
		return l.Type == topologyReconciled && l.Status != conditionTrue && l.Reason == "ClusterUpgrading"
	})
}

func (c *Cluster) Failure() string {
	if c.Phase == "Failed" {
		reason := "no reason given"
		for _, l := range c.Conditions {
			if l.Status == "False" && l.Message != "" {
				reason = l.Message
				break
			}
		}
		return "failed: " + reason
	}
	if c.Talos != nil && c.Talos.Failed != "" {
		return "the Talos upgrade failed on " + c.Talos.Failed
	}
	return ""
}

func (c *Cluster) PausedDeletion() string {
	if c.Deletion == nil {
		return ""
	}
	for _, w := range c.Deletion.Waiting {
		if strings.HasPrefix(w.Reason, provisioner.PausedDeletion) {
			return w.Reason
		}
	}
	return ""
}

func (c *Cluster) Retrying() string {
	if why := c.PausedDeletion(); why != "" {
		return why
	}
	for _, m := range c.Machines {
		if m.Phase == "Failed" {
			return fmt.Sprintf("machine %s failed: %s", m.Name, cmp.Or(m.Waiting, "no reason given"))
		}
	}
	if c.ControllerError != "" {
		return "the controller reports an error: " + c.ControllerError
	}
	return ""
}

func (c *Cluster) Reached() bool {
	if !c.Available || c.Upgrading() || (c.Running != "" && c.Running != c.Version) {
		return false
	}
	if slices.ContainsFunc(c.Conditions, func(l Condition) bool { return l.Type == topologyReconciled && l.Status != conditionTrue }) {
		return false
	}
	if !c.ControlPlane.Steady() || !c.Workers.Steady() {
		return false
	}
	return !slices.ContainsFunc(c.Machines, func(m Machine) bool { return !m.Ready })
}

func (c *Cluster) MachinesOn(version string) bool {
	return !slices.ContainsFunc(c.Machines, func(m Machine) bool { return m.Version != version })
}

func (c *Cluster) Settled(fewest, most int32) (bool, error) {
	if why := c.Failure(); why != "" {
		return false, errors.New(why)
	}
	if c.Paused {
		return false, errors.New("the cluster is paused: resume it for the change to go on")
	}
	if c.Deleting {
		return false, errors.New("the cluster is being deleted")
	}
	return c.Reached() && !c.Changing && c.Workers.Desired >= fewest && c.Workers.Desired <= most, nil
}
