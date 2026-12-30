package ui

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// A machine of a change is in the state its Cluster API object says, since the moment it began.
func TestAMachineOfAChangeSaysWhereItIs(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	made := at.Add(time.Minute)
	infra := metav1.NewTime(at.Add(2 * time.Minute))
	deleting := func(reason string) clusterv1.Machine {
		m := machineAt("one-w-old", workerRole, metav1.ConditionTrue, at.Add(-time.Hour))
		m.DeletionTimestamp = new(metav1.NewTime(at.Add(5 * time.Minute)))
		m.Status.Conditions = append(m.Status.Conditions, metav1.Condition{Type: clusterv1.MachineDeletingCondition, Status: metav1.ConditionTrue, Reason: reason, Message: "waiting on " + reason})
		return m
	}
	fresh := func(phase, node string, ready metav1.ConditionStatus) clusterv1.Machine {
		m := machineAt("one-w-new", workerRole, ready, made)
		m.Status.Phase, m.Status.NodeRef.Name = phase, node
		m.Status.Conditions = append(m.Status.Conditions, metav1.Condition{Type: clusterv1.MachineInfrastructureReadyCondition, Status: metav1.ConditionTrue, LastTransitionTime: infra})
		return m
	}
	draining := deleting(clusterv1.MachineDeletingDrainingNodeReason)
	draining.Status.Deletion = &clusterv1.MachineDeletionStatus{NodeDrainStartTime: metav1.NewTime(at.Add(6 * time.Minute))}
	// Ready names only the stage, where the Deleting condition names the pods and their budget.
	budgeted := *draining.DeepCopy()
	budgeted.Status.Conditions[0].Status, budgeted.Status.Conditions[0].Message = metav1.ConditionFalse, "Machine deletion in progress"
	budgeted.Spec.Deletion.NodeDrainTimeoutSeconds = new(int32(600))
	const held = "* Pod shop/web-1: cannot evict pod as it would violate the pod's disruption budget"
	budgeted.Status.Conditions[len(budgeted.Status.Conditions)-1].Message = held
	tests := []struct {
		name    string
		machine clusterv1.Machine
		state   string
		since   time.Time
		waiting string
	}{
		{"old one", machineAt("one-w-old", workerRole, metav1.ConditionTrue, at.Add(-time.Hour)), machineWaiting, at, ""},
		{"draining", draining, machineDraining, at.Add(6 * time.Minute), "waiting on DrainingNode\nNo drain time limit"},
		{"held by a budget", budgeted, machineDraining, at.Add(6 * time.Minute), held + "\nDrain times out 2026-10-13T09:16:00Z"},
		{"deleting", deleting(clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason), machineDeleting, at.Add(5 * time.Minute), "waiting on WaitingForInfrastructureDeletion"},
		{"no VM yet", fresh("Provisioning", "", metav1.ConditionFalse), machineCreating, made, "one-w-new waits"},
		{"booting", fresh("Provisioned", "", metav1.ConditionFalse), machineBooting, infra.Time, "one-w-new waits"},
		{"joining", fresh("Running", "one-w-new", metav1.ConditionFalse), machineJoining, infra.Time, "one-w-new waits"},
		{"ready", fresh("Running", "one-w-new", metav1.ConditionTrue), machineReady, made, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := tt.machine
			if tt.waiting == "one-w-new waits" {
				m.Status.Conditions[0].Message = tt.waiting
			}
			got := runMachineOf(&m, at, nil)
			if got.State != tt.state || !got.Since.Equal(tt.since) || got.Waiting != tt.waiting || got.Role != workerRole || got.Pool != "md-0" {
				t.Errorf("machine = %+v, want %s since %v waiting %q", got, tt.state, tt.since, tt.waiting)
			}
		})
	}
}

// The step names the machine it works on now, with the Proxmox VE node where the user sees it.
func TestAStepNamesTheMachineItWorksOn(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	c := cluster("default", "one")
	rec := changeRecord{By: "dev@pve", At: at, Settings: []plannedChange{{Setting: "podSecurity", Effect: effectControlPlane}}}
	old := machineAt("one-cp-old", controlPlaneRole, metav1.ConditionTrue, at.Add(-time.Hour))
	old.DeletionTimestamp = new(metav1.NewTime(at.Add(5 * time.Minute)))
	old.Status.Conditions = append(old.Status.Conditions, metav1.Condition{Type: clusterv1.MachineDeletingCondition, Status: metav1.ConditionTrue, Reason: clusterv1.MachineDeletingDrainingNodeReason})
	fresh := machineAt("one-cp-new", controlPlaneRole, metav1.ConditionTrue, at.Add(time.Minute))
	worker := machineAt("one-w-1", workerRole, metav1.ConditionTrue, at.Add(-time.Hour))
	where := func(m *clusterv1.Machine) vmPlace {
		if m.Name == "one-cp-old" {
			return vmPlace{Node: "pve2", ID: 201, Console: "https://pve.example.org:8006/?vmid=201"}
		}
		return vmPlace{}
	}

	v := changeRun(c, []clusterv1.Machine{old, fresh, worker}, &rec, where)
	st := v.Steps[2]
	if st.Detail != "1 of 1 replaced. Draining one-cp-old on pve2" || v.Phase != "Replace control planes: "+st.Detail {
		t.Errorf("detail = %q, phase = %q", st.Detail, v.Phase)
	}
	if !slices.Equal(runMachineNames(st.Machines), []string{"one-cp-new", "one-cp-old"}) || st.How != controlPlaneHow {
		t.Errorf("machines = %+v, how = %q", st.Machines, st.How)
	}
	if m := st.Machines[1]; m.ProxmoxNode != "pve2" || m.VMID != 201 || m.Console == "" || st.Machines[0].ProxmoxNode != "" {
		t.Errorf("places = %+v", st.Machines)
	}

	// Without a place the node is left out, and a new machine on its way up is named when none goes.
	booting := machineAt("one-cp-new", controlPlaneRole, metav1.ConditionFalse, at.Add(time.Minute))
	booting.Status.Phase = "Provisioned"
	v = changeRun(c, []clusterv1.Machine{booting, worker}, &rec, nil)
	if got := v.Steps[2].Detail; got != "0 of 1 replaced. Booting one-cp-new" {
		t.Errorf("detail = %q", got)
	}
}

// A resize concerns the machines it made and those it removes, not the ones that stay.
func TestAResizeConcernsOnlyTheMachinesItMakesOrRemoves(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	c := cluster("default", "one")
	rec := changeRecord{By: "dev@pve", At: at, Settings: []plannedChange{{Setting: "workerPools", Effect: effectScales}}}
	stays := machineAt("one-w-1", workerRole, metav1.ConditionTrue, at.Add(-time.Hour))
	added := machineAt("one-w-2", workerRole, metav1.ConditionFalse, at.Add(time.Minute))
	v := changeRun(c, []clusterv1.Machine{stays, added}, &rec, nil)
	st := v.Steps[2]
	if st.Name != "Resize" || !slices.Equal(runMachineNames(st.Machines), []string{"one-w-2"}) || st.How != "" {
		t.Errorf("resize = %+v", st)
	}
}

func runMachineNames(list []runMachine) []string {
	names := make([]string, 0, len(list))
	for i := range list {
		names = append(names, list[i].Name)
	}
	return names
}

// The run shows a machine's node, VM and console as the machines read does: only where the user sees the VM.
func TestAChangeRunShowsVMsOnlyWhereTheUserMaySeeThem(t *testing.T) {
	t.Parallel()
	machine := func(name, infra string) *clusterv1.Machine {
		m := &clusterv1.Machine{}
		m.Namespace, m.Name = "default", name
		m.Labels = map[string]string{clusterv1.ClusterNameLabel: "one", clusterv1.MachineControlPlaneLabel: ""}
		m.Spec.ClusterName = "one"
		m.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{Kind: "ProxmoxMachine", APIGroup: "infrastructure.cluster.x-k8s.io", Name: infra}
		return m
	}
	known, hidden := machine("one-cp-a", "one-cp-a-x1"), machine("one-cp-b", "one-cp-b-x2")
	known.CreationTimestamp = metav1.NewTime(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	hidden.CreationTimestamp = known.CreationTimestamp
	c := cluster("default", "one")
	h := newHarness(t, c, known, hidden)
	recordChange(c, "dev@pve", "", h.clock, []plannedChange{{Setting: "podSecurity", Effect: effectControlPlane}})
	if err := h.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	h.accounts.members = []pve.Member{{VMID: 201, Node: "pve2", Type: "qemu", Name: "one-cp-a-x1"}}
	h.server.ProxmoxURL = "https://pve.example.org:8006"
	machinesOf := func(username string) []runMachine {
		b := h.browser()
		b.signIn(username)
		rec := b.do("GET", "/api/runs", "")
		expect(t, rec, http.StatusOK)
		var runs []runView
		if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(runs, func(v runView) bool { return v.Kind == runChange })
		if i < 0 {
			t.Fatalf("no change in the runs: %+v", runs)
		}
		return runs[i].Steps[2].Machines
	}
	admin := machinesOf("admin@pve")
	if len(admin) != 2 || admin[0].ProxmoxNode != "pve2" || admin[0].VMID != 201 || admin[0].Console == "" || admin[1].ProxmoxNode != "" || admin[1].VMID != 0 || admin[1].Console != "" {
		t.Fatalf("admin's machines = %+v", admin)
	}
	if viewer := machinesOf("viewer@pve"); len(viewer) != 2 || viewer[0].Console != "" {
		t.Fatalf("viewer's machines = %+v", viewer)
	}
}
