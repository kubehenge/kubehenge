package ui

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// changeAnnotation records on a cluster the last change made through the interface: who made it,
// when, and what each of its settings does to the machines, which its run follows.
const changeAnnotation = "kubehenge.dev/change"

// runChange is a change of a cluster's settings rolling out.
const runChange = "change"

// How far a step of a run has come.
const (
	stepDone    = "done"
	stepRunning = "running"
	stepWaiting = "waiting"
	stepFailed  = "failed"
)

// changesShown is how long after it was made a change still counts as a run.
const changesShown = 24 * time.Hour

// runStep is one step of a run, in the order the run takes them.
type runStep struct {
	Name string `json:"name"`
	// At is when a finished step ended, so that the time each took shows.
	At     *time.Time `json:"at,omitempty"`
	State  string     `json:"state"`
	Detail string     `json:"detail,omitempty"`
	// How says in what order the step takes its machines.
	How string `json:"how,omitempty"`
	// Machines are those the step concerns, where it works on machines.
	Machines []runMachine `json:"machines,omitempty"`
}

type changeRecord struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
	// From is the version the cluster ran when the change upgraded it.
	From     string          `json:"from,omitempty"`
	Settings []plannedChange `json:"settings"`
}

// recordChange notes a change on the cluster it is made on, in the same update.
func recordChange(c *clusterv1.Cluster, by, from string, at time.Time, settings []plannedChange) {
	raw, err := json.Marshal(changeRecord{By: by, From: from, At: at.UTC().Truncate(time.Second), Settings: settings})
	if err != nil {
		return
	}
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[changeAnnotation] = string(raw)
}

func changeOf(c *clusterv1.Cluster) (changeRecord, bool) {
	var rec changeRecord
	raw, ok := c.Annotations[changeAnnotation]
	if !ok || json.Unmarshal([]byte(raw), &rec) != nil || rec.At.IsZero() {
		return changeRecord{}, false
	}
	return rec, true
}

// recentChange is a cluster's last change, while it still counts as a run: for a day, and for as
// long as its upgrade runs or its machines are stalled.
func recentChange(c *clusterv1.Cluster, now time.Time) (changeRecord, bool) {
	rec, ok := changeOf(c)
	return rec, ok && (now.Sub(rec.At) <= changesShown || provisioner.UpgradeRunning(c) || stalled(c) != "")
}

func (rec *changeRecord) does(effects ...string) bool {
	return slices.ContainsFunc(rec.Settings, func(p plannedChange) bool { return slices.Contains(effects, p.Effect) })
}

// replaced counts the machines of a role a change has to replace: those made since it, ready, of
// those the cluster asks for, and those left from before it.
type replaced struct {
	fresh, old, want int
	// last is when the newest of the fresh machines was made.
	last time.Time
}

func (r replaced) step(name string) runStep {
	st := runStep{Name: name, State: stepRunning, Detail: fmt.Sprintf("%d of %d replaced", min(r.fresh, r.want), r.want)}
	if r.fresh >= r.want && r.old == 0 {
		st.State = stepDone
		if !r.last.IsZero() {
			st.At = &r.last
		}
	}
	return st
}

// changeRun is a cluster's last change as a run: accepted, then the machines it replaces or adds,
// then the cluster settling on it.
func changeRun(c *clusterv1.Cluster, machines []clusterv1.Machine, rec *changeRecord, where placer) runView {
	v := runView{
		ID: "change/" + clusterKey(c.Namespace, c.Name), Kind: runChange, Namespace: c.Namespace, Cluster: c.Name,
		What: "Change cluster", By: rec.By, Started: &rec.At, EventsSince: &rec.At,
	}
	for _, p := range rec.Settings {
		v.Settings = append(v.Settings, p.Setting)
		if p.Setting == settingVersion {
			v.From, v.To = rec.From, c.Spec.Topology.Version
		}
	}
	controlPlane, workers := rolesSince(c, machines, rec.At)
	last := rec.At
	pickup := pickedUp(c, machines, rec.At)
	steps := []runStep{{Name: "Accepted", State: stepDone, At: &rec.At}, pickup}
	if rec.does(effectControlPlane, effectAll) {
		list := runMachinesOf(machines, rec.At, where, func(m *clusterv1.Machine, _ bool) bool { return isControlPlane(m) })
		step := controlPlane.step("Replace control planes")
		steps = append(steps, withMachines(&step, list, controlPlaneHow))
	}
	if rec.does(effectWorkers, effectAll) {
		list := runMachinesOf(machines, rec.At, where, func(m *clusterv1.Machine, _ bool) bool { return !isControlPlane(m) })
		step := workers.step("Replace workers")
		steps = append(steps, withMachines(&step, list, workersHow))
	}
	if rec.does(effectScales) {
		list := runMachinesOf(machines, rec.At, where, func(m *clusterv1.Machine, fresh bool) bool { return fresh || !m.DeletionTimestamp.IsZero() })
		step := scaled(c, machines)
		steps = append(steps, withMachines(&step, list, ""))
	}
	if pickup.State != stepDone {
		for i := 1; i < len(steps); i++ {
			if steps[i].State == stepRunning && steps[i].Name != pickup.Name {
				steps[i].State = stepWaiting
			}
		}
	}
	for i := range machines {
		if t := machines[i].CreationTimestamp.Time; t.After(last) {
			last = t
		}
	}
	settle, at := settleStep(c, steps)
	if at.After(last) {
		last = at
	}
	steps = append(steps, settle)
	v.Steps, v.State, v.Phase = steps, runRunning, phaseOf(steps)
	switch {
	case settle.State == stepDone:
		v.State, v.Phase, v.Finished = runSucceeded, "", &last
	case stalled(c) != "":
		// Still under way, as Cluster API keeps at it, but waiting for someone to look.
		v.State, v.Error = runStalled, stalled(c)
	}
	return v
}

// pickedUp is the step between a change being accepted and the cluster's topology carrying it,
// after which its machines start to roll. It is done once the topology is reconciled at the
// cluster's current generation, or a machine made since the change shows the rollout began.
func pickedUp(c *clusterv1.Cluster, machines []clusterv1.Machine, at time.Time) runStep {
	step := runStep{Name: "Start rollout", State: stepDone}
	for i := range machines {
		if t := machines[i].CreationTimestamp.Time; t.After(at) && (step.At == nil || t.Before(*step.At)) {
			step.At = &t
		}
	}
	if step.At != nil {
		return step
	}
	reconciled := meta.FindStatusCondition(c.Status.Conditions, clusterv1.ClusterTopologyReconciledCondition)
	if c.Status.ObservedGeneration >= c.Generation && reconciled != nil && reconciled.Status == metav1.ConditionTrue {
		if t := reconciled.LastTransitionTime.Time; t.After(at) {
			step.At = &t
		}
		return step
	}
	step.State, step.Detail = stepRunning, "Waiting for the cluster to take the change"
	if reconciled != nil && reconciled.Status != metav1.ConditionTrue && reconciled.Message != "" {
		step.Detail = reconciled.Message
	}
	return step
}

// settleStep waits for the steps before it, then for the cluster's topology to take the change in
// and the cluster to be available, and says when it became so.
func settleStep(c *clusterv1.Cluster, before []runStep) (runStep, time.Time) {
	settle := runStep{Name: "Cluster ready", State: stepWaiting}
	if slices.ContainsFunc(before, func(s runStep) bool { return s.State != stepDone }) {
		return settle, time.Time{}
	}
	reconciled := meta.FindStatusCondition(c.Status.Conditions, clusterv1.ClusterTopologyReconciledCondition)
	available := meta.FindStatusCondition(c.Status.Conditions, clusterv1.ClusterAvailableCondition)
	settle.State = stepRunning
	switch {
	case c.Status.ObservedGeneration < c.Generation || reconciled == nil || reconciled.Status != metav1.ConditionTrue:
		if reconciled != nil {
			settle.Detail = reconciled.Message
		}
	case available == nil || available.Status != metav1.ConditionTrue:
		if available != nil {
			settle.Detail = available.Message
		}
	default:
		settle.State = stepDone
		settle.At = &available.LastTransitionTime.Time
		return settle, available.LastTransitionTime.Time
	}
	return settle, time.Time{}
}

// phaseOf says how far a run has come: the step it is on, with how far that has.
func phaseOf(steps []runStep) string {
	for _, s := range steps {
		if s.State != stepRunning {
			continue
		}
		if s.Detail == "" {
			return s.Name
		}
		return s.Name + ": " + s.Detail
	}
	return ""
}

// rolesSince counts the control-plane machines and the workers made since a change, ready, and
// those still there from before it.
func rolesSince(c *clusterv1.Cluster, machines []clusterv1.Machine, at time.Time) (replaced, replaced) {
	var controlPlane, workers replaced
	for i := range machines {
		m := &machines[i]
		if !m.DeletionTimestamp.IsZero() && m.CreationTimestamp.After(at) {
			continue
		}
		role := &workers
		if _, cp := m.Labels[clusterv1.MachineControlPlaneLabel]; cp {
			role = &controlPlane
		}
		switch {
		case m.CreationTimestamp.Time.Before(at):
			role.old++
		case meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition):
			role.fresh++
			role.last = later(role.last, m.CreationTimestamp.Time)
		}
	}
	controlPlane.want, workers.want = wanted(c, machines)
	return controlPlane, workers
}

// wanted are the control-plane machines and the workers a cluster asks for. An autoscaled pool
// asks for those it has.
func wanted(c *clusterv1.Cluster, machines []clusterv1.Machine) (int, int) {
	has := map[string]int{}
	controlPlane := 0
	for i := range machines {
		m := &machines[i]
		if !m.DeletionTimestamp.IsZero() {
			continue
		}
		if _, cp := m.Labels[clusterv1.MachineControlPlaneLabel]; cp {
			controlPlane++
			continue
		}
		has[m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]]++
	}
	if n := c.Spec.Topology.ControlPlane.Replicas; n != nil {
		controlPlane = int(*n)
	}
	workers := 0
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		md := &c.Spec.Topology.Workers.MachineDeployments[i]
		if md.Replicas != nil {
			workers += int(*md.Replicas)
		} else {
			workers += has[md.Name]
		}
	}
	return controlPlane, workers
}

// scaled is the step of a change that adds or removes machines: done once the cluster has the
// machines it asks for, each ready.
func scaled(c *clusterv1.Cluster, machines []clusterv1.Machine) runStep {
	controlPlane, workers := wanted(c, machines)
	ready, all := 0, 0
	for i := range machines {
		m := &machines[i]
		all++
		if m.DeletionTimestamp.IsZero() && meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition) {
			ready++
		}
	}
	want := controlPlane + workers
	st := runStep{Name: "Resize", State: stepRunning, Detail: fmt.Sprintf("%d of %d ready", min(ready, want), want)}
	if ready == want && all == want {
		st.State = stepDone
	}
	return st
}
