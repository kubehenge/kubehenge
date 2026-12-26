package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Where a machine of a change is: a new one on its way to ready, an old one waiting for its turn
// and on its way out.
const (
	machineCreating = "Creating VM"
	machineBooting  = "Booting"
	machineJoining  = "Joining"
	machineReady    = "Ready"
	machineWaiting  = "Waiting"
	machineDraining = "Draining"
	machineDeleting = "Deleting"
)

// doing says what is happening to the machine named after it, by the state it is in.
var doing = map[string]string{
	machineCreating: "Creating VM for",
	machineBooting:  "Booting",
	machineJoining:  "Joining",
	machineDraining: "Draining",
	machineDeleting: machineDeleting,
}

// The order Cluster API takes in replacing machines, for the info beside the step.
const (
	controlPlaneHow = "One at a time. A new control plane joins before an old one is drained and deleted."
	workersHow      = "Each pool by its rollout settings. New workers start before old ones are drained and deleted."
)

// vmPlace is where a machine's VM runs, as far as the user may see it.
type vmPlace struct {
	Node    string
	ID      int
	Console string
}

// placer finds where a machine's VM runs. Nil, or a zero place, says nothing of it.
type placer func(m *clusterv1.Machine) vmPlace

// runMachine is a machine a step of a change concerns: a new one the change made, or an old one it
// leaves to go.
type runMachine struct {
	Name string `json:"name"`
	Role string `json:"role"`
	Pool string `json:"pool,omitempty"`
	// ProxmoxNode, VMID and Console are set where the user may see the VM.
	ProxmoxNode string `json:"proxmoxNode,omitempty"`
	VMID        int    `json:"vmid,omitempty"`
	Console     string `json:"console,omitempty"`
	State       string `json:"state"`
	// Waiting is what keeps a machine that is not ready, or not gone, from being so.
	Waiting string    `json:"waiting,omitempty"`
	Since   time.Time `json:"since"`
}

// runMachinesOf lists, by name, the machines a change concerns that wanted accepts: those made
// since it and those left from before it.
func runMachinesOf(machines []clusterv1.Machine, at time.Time, where placer, wanted func(m *clusterv1.Machine, fresh bool) bool) []runMachine {
	var list []runMachine
	for i := range machines {
		m := &machines[i]
		fresh := !m.CreationTimestamp.Time.Before(at)
		if fresh && !m.DeletionTimestamp.IsZero() || !wanted(m, fresh) {
			continue
		}
		list = append(list, runMachineOf(m, at, where))
	}
	slices.SortFunc(list, func(a, b runMachine) int { return strings.Compare(a.Name, b.Name) })
	return list
}

func runMachineOf(m *clusterv1.Machine, at time.Time, where placer) runMachine {
	mv := machineOf(m, "")
	rm := runMachine{Name: m.Name, Role: mv.Role, Pool: mv.Pool, Waiting: mv.Waiting}
	rm.State, rm.Since = runStateOf(m, at)
	if where != nil {
		p := where(m)
		rm.ProxmoxNode, rm.VMID, rm.Console = p.Node, p.ID, p.Console
	}
	switch rm.State {
	case machineReady, machineWaiting:
		rm.Waiting = ""
	case machineDraining, machineDeleting:
		c := meta.FindStatusCondition(m.Status.Conditions, clusterv1.MachineDeletingCondition)
		if c == nil {
			break
		}
		// A drain's Ready message only names the stage, where this one names the pods and budgets.
		if c.Message != "" && (rm.Waiting == "" || rm.State == machineDraining) {
			rm.Waiting = c.Message
		}
		if c.Reason == clusterv1.MachineDeletingDrainingNodeReason {
			rm.Waiting = strings.TrimSpace(rm.Waiting + "\n" + drainLimit(m))
		}
	}
	return rm
}

// drainLimit says when Cluster API gives a machine's drain up and deletes it all the same.
func drainLimit(m *clusterv1.Machine) string {
	seconds := m.Spec.Deletion.NodeDrainTimeoutSeconds
	if seconds == nil || *seconds == 0 {
		return "No drain time limit"
	}
	if d := m.Status.Deletion; d != nil && !d.NodeDrainStartTime.IsZero() {
		until := d.NodeDrainStartTime.Add(time.Duration(*seconds) * time.Second)
		return "Drain times out " + until.UTC().Format(time.RFC3339)
	}
	return ""
}

// runStateOf says where a machine of a change is, and since when it has been. A moment Cluster API
// does not date counts from the last one it does.
func runStateOf(m *clusterv1.Machine, at time.Time) (string, time.Time) {
	created := m.CreationTimestamp.Time
	since := func(condition string) time.Time {
		if c := meta.FindStatusCondition(m.Status.Conditions, condition); c != nil && !c.LastTransitionTime.IsZero() {
			return c.LastTransitionTime.Time
		}
		return created
	}
	switch {
	case !m.DeletionTimestamp.IsZero():
		c := meta.FindStatusCondition(m.Status.Conditions, clusterv1.MachineDeletingCondition)
		draining := []string{clusterv1.MachineDeletingWaitingForPreDrainHookReason, clusterv1.MachineDeletingDrainingNodeReason, clusterv1.MachineDeletingWaitingForVolumeDetachReason}
		if c != nil && slices.Contains(draining, c.Reason) {
			start := m.DeletionTimestamp.Time
			if d := m.Status.Deletion; d != nil && !d.NodeDrainStartTime.IsZero() {
				start = d.NodeDrainStartTime.Time
			}
			return machineDraining, start
		}
		return machineDeleting, m.DeletionTimestamp.Time
	case created.Before(at):
		return machineWaiting, at
	case meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition):
		return machineReady, since(clusterv1.MachineReadyCondition)
	case m.Status.NodeRef.Name != "":
		return machineJoining, since(clusterv1.MachineInfrastructureReadyCondition)
	case m.Status.Phase == string(clusterv1.MachinePhaseProvisioned) || m.Status.Phase == string(clusterv1.MachinePhaseRunning):
		return machineBooting, since(clusterv1.MachineInfrastructureReadyCondition)
	}
	return machineCreating, created
}

// stateWord is a machine's state as it reads inside a sentence.
func stateWord(m *clusterv1.Machine) string {
	state, _ := runStateOf(m, time.Time{})
	if state == machineCreating {
		return "creating VM"
	}
	return strings.ToLower(state)
}

// working is the machine a step is busy with now: the one being taken out, else the first new one
// on its way up.
func working(list []runMachine) (runMachine, bool) {
	for _, states := range [][]string{{machineDraining, machineDeleting}, {machineJoining, machineBooting, machineCreating}} {
		if i := slices.IndexFunc(list, func(m runMachine) bool { return slices.Contains(states, m.State) }); i >= 0 {
			return list[i], true
		}
	}
	return runMachine{}, false
}

// withMachines gives a step the machines it concerns, and its detail the one it works on now.
func withMachines(st *runStep, list []runMachine, how string) runStep {
	st.Machines, st.How = list, how
	if m, ok := working(list); ok {
		on := ""
		if m.ProxmoxNode != "" {
			on = " on " + m.ProxmoxNode
		}
		if st.Detail != "" {
			st.Detail += ". "
		}
		st.Detail += fmt.Sprintf("%s %s%s", doing[m.State], m.Name, on)
	}
	return *st
}
