package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func clusterMachine(cluster, name string) *clusterv1.Machine {
	return &clusterv1.Machine{
		Namespace: "default", Name: name,
		Labels: map[string]string{clusterv1.ClusterNameLabel: cluster, clusterv1.MachineControlPlaneLabel: ""},
	}
}

func TestMachinesAreMarkedForReplacementAndKept(t *testing.T) {
	t.Parallel()
	mine, theirs := clusterMachine("one", "one-cp-1"), clusterMachine("two", "two-cp-1")
	one := cluster("default", "one")
	one.Spec.Topology.ControlPlane.Replicas = new(int32(provisioner.QuorumSafeReplicas))
	h := newHarness(t, one, cluster("default", "two"), mine, theirs)
	marked := func(m *clusterv1.Machine) bool {
		t.Helper()
		got := &clusterv1.Machine{}
		if err := h.kube.Get(context.Background(), client.ObjectKeyFromObject(m), got); err != nil {
			t.Fatal(err)
		}
		_, ok := got.Annotations[clusterv1.RemediateMachineAnnotation]
		return ok
	}
	const path = "/api/clusters/default/one/machines/one-cp-1/replacement"

	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("PUT", path, ""), http.StatusForbidden)

	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("PUT", path, ""), http.StatusNoContent)
	if !marked(mine) {
		t.Fatal("the machine is not marked for replacement")
	}
	rec := dev.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	var v struct {
		Machines []machineView `json:"machines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Machines) != 1 || !v.Machines[0].Replacing {
		t.Errorf("machines after marking %+v", v.Machines)
	}

	expect(t, dev.do("DELETE", path, ""), http.StatusNoContent)
	if marked(mine) {
		t.Error("the mark stays after taking it back")
	}

	// A machine is reached only through its own cluster.
	expect(t, dev.do("PUT", "/api/clusters/default/one/machines/two-cp-1/replacement", ""), http.StatusNotFound)
	expect(t, dev.do("PUT", "/api/clusters/default/one/machines/one-cp-9/replacement", ""), http.StatusNotFound)
	if marked(theirs) {
		t.Error("another cluster's machine is marked")
	}
}

func TestReplacingAndDeletingMachinesIsRefusedWhereItCannotWork(t *testing.T) {
	t.Parallel()
	paused := cluster("default", "paused")
	paused.Spec.Paused = new(true)
	rolling := cluster("default", "rolling")
	rolling.Spec.Topology.ControlPlane.Replicas = new(int32(provisioner.QuorumSafeReplicas))
	rolling.Status.Conditions = []metav1.Condition{{
		Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionFalse,
		Reason: clusterv1.ClusterTopologyReconciledClusterUpgradingReason,
	}}
	lone := cluster("default", "lone")
	worker := func(cluster, name string) *clusterv1.Machine {
		m := clusterMachine(cluster, name)
		m.Labels = map[string]string{clusterv1.ClusterNameLabel: cluster, clusterv1.ClusterTopologyMachineDeploymentNameLabel: "md-0"}
		return m
	}
	h := newHarness(t, paused, rolling, lone,
		clusterMachine("paused", "paused-cp-1"), worker("paused", "paused-w-1"),
		clusterMachine("rolling", "rolling-cp-1"), worker("rolling", "rolling-w-1"),
		clusterMachine("lone", "lone-cp-1"), worker("lone", "lone-w-1"))
	dev := h.browser()
	dev.signIn("dev@pve")
	refused := func(method, path, want string) {
		t.Helper()
		rec := dev.do(method, path, "")
		expect(t, rec, http.StatusConflict)
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s %s answered %s, want %q", method, path, rec.Body.String(), want)
		}
	}
	refused("PUT", "/api/clusters/default/paused/machines/paused-cp-1/replacement", "Resume the cluster first")
	refused("DELETE", "/api/clusters/default/paused/machines/paused-w-1", "Resume the cluster first")
	refused("PUT", "/api/clusters/default/rolling/machines/rolling-cp-1/replacement", "Upgrading to")
	refused("DELETE", "/api/clusters/default/rolling/machines/rolling-w-1", "Upgrading to")
	refused("PUT", "/api/clusters/default/lone/machines/lone-cp-1/replacement", "Scale the control plane up first")
	// A worker has no etcd to keep, and a view says what each machine may not do.
	expect(t, dev.do("PUT", "/api/clusters/default/lone/machines/lone-w-1/replacement", ""), http.StatusNoContent)
	for name, want := range map[string]string{"paused": actionReplace, "lone": actionReplace} {
		rec := dev.do("GET", "/api/clusters/default/"+name, "")
		expect(t, rec, http.StatusOK)
		var v struct {
			Machines []machineView `json:"machines"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if _, ok := v.Machines[0].Blocked[want]; !ok || v.Machines[0].Role != controlPlaneRole {
			t.Errorf("%s: first machine %+v", name, v.Machines[0])
		}
	}
}

func TestAStuckMachineIsForgottenOnAnAdministratorsWord(t *testing.T) {
	t.Parallel()
	stuck := clusterMachine("one", "one-cp-1")
	stuck.Finalizers = []string{clusterv1.MachineFinalizer}
	stuck.DeletionTimestamp = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	healthy := clusterMachine("one", "one-cp-2")
	h := newHarness(t, cluster("default", "one"), stuck, healthy)
	const path = "/api/clusters/default/one/machines/one-cp-1/forgotten"
	annotations := func(name string) map[string]string {
		t.Helper()
		got := &clusterv1.Machine{}
		if err := h.kube.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: name}, got); err != nil {
			t.Fatal(err)
		}
		return got.Annotations
	}

	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("PUT", path, `{"confirm":"one-cp-1"}`), http.StatusForbidden)

	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("PUT", path, `{"confirm":"another"}`), http.StatusUnprocessableEntity)
	expect(t, dev.do("PUT", "/api/clusters/default/one/machines/one-cp-2/forgotten", `{"confirm":"one-cp-2"}`), http.StatusConflict)
	if _, asked := annotations("one-cp-1")[provisioner.ForgetAnnotation]; asked {
		t.Fatal("a refused request marked the machine")
	}
	expect(t, dev.do("PUT", path, `{"confirm":"one-cp-1"}`), http.StatusAccepted)
	if got := annotations("one-cp-1")[provisioner.ForgetAnnotation]; got != "one-cp-1" {
		t.Errorf("annotation %q, want the machine's name", got)
	}
	if _, asked := annotations("one-cp-2")[provisioner.ForgetAnnotation]; asked {
		t.Error("another machine is marked")
	}
}

func TestAWorkerIsDeletedAndItsPoolShrinks(t *testing.T) {
	t.Parallel()
	worker := clusterMachine("one", "one-md-0-a")
	delete(worker.Labels, clusterv1.MachineControlPlaneLabel)
	worker.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel] = "md-0"
	controlPlane := clusterMachine("one", "one-cp-1")
	scaled := cluster("default", "two")
	scaled.Spec.Topology.Workers.MachineDeployments[0].Metadata.Annotations = map[string]string{
		provisioner.AutoscalerMinAnnotation: "1", provisioner.AutoscalerMaxAnnotation: "3",
	}
	scaledWorker := clusterMachine("two", "two-md-0-a")
	delete(scaledWorker.Labels, clusterv1.MachineControlPlaneLabel)
	scaledWorker.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel] = "md-0"
	h := newHarness(t, cluster("default", "one"), scaled, worker, controlPlane, scaledWorker)
	const path = "/api/clusters/default/one/machines/one-md-0-a"

	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("DELETE", path, ""), http.StatusForbidden)

	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("DELETE", path, ""), http.StatusNoContent)
	got := &clusterv1.Machine{}
	if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(worker), got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Annotations[clusterv1.DeleteMachineAnnotation]; !ok {
		t.Error("the worker is not marked to go first")
	}
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "one"}, c); err != nil {
		t.Fatal(err)
	}
	before := *cluster("default", "one").Spec.Topology.Workers.MachineDeployments[0].Replicas
	if n := *c.Spec.Topology.Workers.MachineDeployments[0].Replicas; n != before-1 {
		t.Errorf("md-0 has %d workers, want %d", n, before-1)
	}

	// A control plane is replaced, not deleted, and an autoscaled pool's workers are the autoscaler's.
	expect(t, dev.do("DELETE", "/api/clusters/default/one/machines/one-cp-1", ""), http.StatusConflict)
	expect(t, dev.do("DELETE", "/api/clusters/default/two/machines/two-md-0-a", ""), http.StatusConflict)
	expect(t, dev.do("DELETE", "/api/clusters/default/one/machines/two-md-0-a", ""), http.StatusNotFound)
	if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(scaledWorker), got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Annotations[clusterv1.DeleteMachineAnnotation]; ok {
		t.Error("an autoscaled pool's worker is marked")
	}
}

func TestAMachineKubehengeHoldsSaysWhyAndUntilWhen(t *testing.T) {
	t.Parallel()
	m := clusterMachine("one", "one-cp-1")
	since := time.Date(2027, 1, 2, 14, 10, 0, 0, time.UTC)
	m.Annotations = map[string]string{
		clusterv1.MachineSkipRemediationAnnotation: "",
		provisioner.HoldAnnotation:                 "Proxmox VE node pve2 is offline",
		provisioner.HoldSinceAnnotation:            since.Format(time.RFC3339),
		provisioner.HoldUntilAnnotation:            since.Add(45 * time.Minute).Format(time.RFC3339),
	}
	h := newHarness(t, cluster("default", "one"), m, clusterMachine("one", "one-cp-2"))
	b := h.browser()
	b.signIn("viewer@pve")
	rec := b.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	var v struct {
		Machines []machineView `json:"machines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Machines) != 2 {
		t.Fatalf("machines %+v", v.Machines)
	}
	for _, mv := range v.Machines {
		switch mv.Name {
		case "one-cp-1":
			if mv.Held != "Proxmox VE node pve2 is offline" || !mv.HeldUntil.Equal(since.Add(45*time.Minute)) {
				t.Errorf("held machine %+v", mv)
			}
		default:
			if mv.Held != "" || !mv.HeldUntil.IsZero() {
				t.Errorf("a machine nothing holds: %+v", mv)
			}
		}
	}
}

func TestAMarkedMachineSaysWhatHoldsItsReplacementBack(t *testing.T) {
	t.Parallel()
	m := clusterMachine("one", "one-cp-1")
	m.Annotations = map[string]string{clusterv1.RemediateMachineAnnotation: ""}
	m.Status.Conditions = []metav1.Condition{
		{Type: clusterv1.MachineReadyCondition, Status: metav1.ConditionTrue},
		{
			Type: clusterv1.MachineOwnerRemediatedCondition, Status: metav1.ConditionFalse,
			Message: "KubeadmControlPlane can't remediate this machine because this could result in etcd loosing quorum",
		},
	}
	h := newHarness(t, cluster("default", "one"), m)
	b := h.browser()
	b.signIn("viewer@pve")
	rec := b.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	var v struct {
		Machines []machineView `json:"machines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Machines) != 1 || !v.Machines[0].Replacing || v.Machines[0].Waiting != m.Status.Conditions[1].Message {
		t.Errorf("machines %+v", v.Machines)
	}
}

// A machine whose VM's firewall cannot be written says so in the row's waiting text, ready or not.
func TestMachineRowSaysTheFirewallIsNotWritten(t *testing.T) {
	t.Parallel()
	m := clusterMachine("one", "one-cp-0")
	m.Status.Conditions = []metav1.Condition{
		{Type: clusterv1.MachineReadyCondition, Status: metav1.ConditionTrue, Reason: "Ready"},
		{Type: provisioner.FirewallNotWrittenCondition, Status: metav1.ConditionTrue, Reason: "WriteFailed", Message: "The firewall of this machine's VM is not written: 403"},
	}
	if got := machineOf(m, "pve1").Waiting; got != "The firewall of this machine's VM is not written: 403" {
		t.Errorf("waiting = %q", got)
	}
	m.Status.Conditions[1].Status = metav1.ConditionFalse
	if got := machineOf(m, "pve1").Waiting; got != "" {
		t.Errorf("waiting = %q once the firewall is written", got)
	}
}

// A machine whose VM runs without its address shows why in the row's waiting text, and one that is
// ready shows nothing of it.
func TestMachineRowSaysTheAddressIsUnavailable(t *testing.T) {
	t.Parallel()
	m := clusterMachine("one", "one-cp-0")
	m.Status.Conditions = []metav1.Condition{
		{Type: clusterv1.MachineReadyCondition, Status: metav1.ConditionFalse, Reason: "NotReady", Message: "Waiting for the node"},
		{Type: provisioner.AddressUnavailableCondition, Status: metav1.ConditionTrue, Reason: provisioner.AddressInUseReason, Message: "192.0.2.9 is in use by another host (02:00:00:00:00:09)"},
	}
	if got := machineOf(m, "pve1").Waiting; got != "192.0.2.9 is in use by another host (02:00:00:00:00:09)" {
		t.Errorf("waiting = %q", got)
	}
	m.Status.Conditions[0].Status = metav1.ConditionTrue
	if got := machineOf(m, "pve1").Waiting; got != "" {
		t.Errorf("a ready machine waits for %q", got)
	}
	m.Status.Conditions[0].Status = metav1.ConditionFalse
	m.Status.Conditions[1].Status = metav1.ConditionFalse
	if got := machineOf(m, "pve1").Waiting; got != "Waiting for the node" {
		t.Errorf("waiting = %q", got)
	}
}
