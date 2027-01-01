package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	machineCreating = "Creating VM"
	machineBooting  = "Booting"
	machineJoining  = "Joining"
	machineReady    = "Ready"
	machineWaiting  = "Waiting"
	machineDraining = "Draining"
	machineDeleting = "Deleting"
)

var doing = map[string]string{
	machineCreating: "Creating VM for",
	machineBooting:  "Booting",
	machineJoining:  "Joining",
	machineDraining: "Draining",
	machineDeleting: machineDeleting,
}

const (
	controlPlaneHow = "One at a time. A new control plane joins before an old one is drained and deleted."
	workersHow      = "Each pool by its rollout settings. New workers start before old ones are drained and deleted."
)

type vmPlace struct {
	Node    string
	ID      int
	Console string
}

type placer func(m *clusterv1.Machine) vmPlace

type runMachine struct {
	Name        string    `json:"name"`
	Role        string    `json:"role"`
	Pool        string    `json:"pool,omitempty"`
	ProxmoxNode string    `json:"proxmoxNode,omitempty"`
	VMID        int       `json:"vmid,omitempty"`
	Console     string    `json:"console,omitempty"`
	State       string    `json:"state"`
	Waiting     string    `json:"waiting,omitempty"`
	Since       time.Time `json:"since"`
}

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
		if c.Message != "" && (rm.Waiting == "" || rm.State == machineDraining) {
			rm.Waiting = c.Message
		}
		if c.Reason == clusterv1.MachineDeletingDrainingNodeReason {
			rm.Waiting = strings.TrimSpace(rm.Waiting + "\n" + drainLimit(m))
		}
	}
	return rm
}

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

func stateWord(m *clusterv1.Machine) string {
	state, _ := runStateOf(m, time.Time{})
	if state == machineCreating {
		return "creating VM"
	}
	return strings.ToLower(state)
}

func working(list []runMachine) (runMachine, bool) {
	for _, states := range [][]string{{machineDraining, machineDeleting}, {machineJoining, machineBooting, machineCreating}} {
		if i := slices.IndexFunc(list, func(m runMachine) bool { return slices.Contains(states, m.State) }); i >= 0 {
			return list[i], true
		}
	}
	return runMachine{}, false
}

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
