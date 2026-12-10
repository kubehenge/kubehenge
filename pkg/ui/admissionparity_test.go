package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// Each test here sends the interface a change it refuses, then puts the same change to the
// controller's admission validator, as kubectl or GitOps would reach it. Both have to refuse.

type twoNodes struct{}

func (twoNodes) OnlineNodes(context.Context) ([]provisioner.Node, error) {
	return []provisioner.Node{{Name: "pve1", CPULevel: 3}, {Name: "pve2", CPULevel: 3}}, nil
}

// knownNodes is a Proxmox VE with two nodes and nothing else the checks would read.
type knownNodes struct{}

func (knownNodes) Sites(context.Context) (*provisioner.Sites, error) {
	return &provisioner.Sites{Nodes: []string{"pve1", "pve2"}}, nil
}

// admissionOver is the admission validator over the harness's objects, with two nodes online. It
// first proves itself on the harness's cluster: an unchanged cluster passes and four control planes
// do not.
func admissionOver(t *testing.T, h *harness, old *clusterv1.Cluster) *provisioner.ClusterValidator {
	t.Helper()
	v := &provisioner.ClusterValidator{Hooks: &provisioner.Hooks{Reader: h.kube, ClassNamespace: "kubehenge-system", Nodes: twoNodes{}, Sites: knownNodes{}}}
	if _, err := v.ValidateUpdate(t.Context(), old, old.DeepCopy()); err != nil {
		t.Fatalf("the harness's own cluster does not pass admission unchanged: %v", err)
	}
	four := int32(4)
	even := old.DeepCopy()
	even.Spec.Topology.ControlPlane.Replicas = &four
	if _, err := v.ValidateUpdate(t.Context(), old, even); err == nil {
		t.Fatal("the validator admits four control planes, so it proves nothing here")
	}
	return v
}

func TestInterfaceAndAdmissionBothRefuseAChangeToAClusterBeingDeleted(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	c.Finalizers = []string{"kubehenge.dev/parity"}
	h := newHarness(t, c.DeepCopy())
	stored := &clusterv1.Cluster{}
	if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(c), stored); err != nil {
		t.Fatal(err)
	}
	v := admissionOver(t, h, stored)
	if err := h.kube.Delete(t.Context(), stored); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(c), stored); err != nil || stored.DeletionTimestamp.IsZero() {
		t.Fatalf("the cluster is not being deleted: %v", err)
	}
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("PATCH", "/api/clusters/default/one", `{"controlPlaneReplicas":3}`), http.StatusConflict)

	scaled := stored.DeepCopy()
	three := int32(3)
	scaled.Spec.Topology.ControlPlane.Replicas = &three
	if _, err := v.ValidateUpdate(t.Context(), stored, scaled); err == nil {
		t.Error("admission admits three control planes on a cluster being deleted, which the interface refuses with 409")
	}
	unfinalized := stored.DeepCopy()
	unfinalized.Finalizers = nil
	if _, err := v.ValidateUpdate(t.Context(), stored, unfinalized); err != nil {
		t.Errorf("admission refuses the removal of a finalizer from a cluster being deleted: %v", err)
	}
}

func TestInterfaceAndAdmissionBothRefuseTheSameAllowedNodes(t *testing.T) {
	t.Parallel()
	old := cluster("default", "one")
	h := newHarness(t, old.DeepCopy())
	b := h.browser()
	b.signIn("dev@pve")
	v := admissionOver(t, h, old)
	for _, nodes := range []string{`[]`, `["pve1","pve1"]`, `["pve8"]`} {
		expect(t, b.do("PATCH", "/api/clusters/default/one", `{"variables":{"allowedNodes":`+nodes+`}}`), http.StatusUnprocessableEntity)
		kept := old.DeepCopy()
		setVariable(kept, "allowedNodes", json.RawMessage(nodes))
		if _, err := v.ValidateUpdate(t.Context(), old, kept); err == nil {
			t.Errorf("admission admits allowedNodes %s, which the interface refuses with 422", nodes)
		}
	}
}

func TestInterfaceAndAdmissionBothRefuseAChangedStorage(t *testing.T) {
	t.Parallel()
	old := cluster("default", "one")
	h := newHarness(t, old.DeepCopy())
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("PATCH", "/api/clusters/default/one", `{"variables":{"storage":"tank"}}`), http.StatusUnprocessableEntity)

	v := admissionOver(t, h, old)
	moved := old.DeepCopy()
	setVariable(moved, "storage", json.RawMessage(`"tank"`))
	if _, err := v.ValidateUpdate(t.Context(), old, moved); err == nil {
		t.Error("admission admits storage local-lvm changed to tank, which the interface refuses with 422")
	}
}

// noted is a cluster that a restore or a Talos upgrade keeps busy, with the note of it.
func noted(note string) *clusterv1.Cluster {
	c := cluster("default", "one")
	c.Annotations = map[string]string{note: "x"}
	if note == provisioner.EtcdRestoreAnnotation {
		c.Spec.Paused = new(true)
	}
	return c
}

func TestInterfaceAndAdmissionBothRefuseDeletingABusyCluster(t *testing.T) {
	t.Parallel()
	for note, why := range map[string]string{provisioner.EtcdRestoreAnnotation: provisioner.RestoreRunning, provisioner.TalosUpgradingAnnotation: provisioner.TalosUpgradeRunning} {
		old := noted(note)
		h := newHarness(t, old.DeepCopy())
		b := h.browser()
		b.signIn("admin@pve")
		rec := b.do("DELETE", "/api/clusters/default/one", `{"confirm":"one"}`)
		expect(t, rec, http.StatusConflict)
		if !strings.Contains(rec.Body.String(), provisioner.BusyRefusal(why)) {
			t.Errorf("%s: the interface says %s", note, rec.Body)
		}
		// kubectl's allow-deletion annotation does not lift it.
		allowed := old.DeepCopy()
		allowed.Annotations[provisioner.AllowDeletionAnnotation] = "admin"
		_, err := admissionOver(t, h, old).ValidateDelete(t.Context(), allowed)
		if err == nil || !strings.Contains(err.Error(), provisioner.BusyRefusal(why)) {
			t.Errorf("%s: admission says %v, want %q", note, err, provisioner.BusyRefusal(why))
		}
	}
}

func TestInterfaceAndAdmissionBothRefuseAChangeAndAResumeDuringARestore(t *testing.T) {
	t.Parallel()
	old := noted(provisioner.EtcdRestoreAnnotation)
	h := newHarness(t, old.DeepCopy())
	b := h.browser()
	b.signIn("admin@pve")
	v := admissionOver(t, h, old)
	blocked := clusterBlocks(old, time.Now())
	for _, action := range []string{actionScale, actionResume} {
		if got := blocked[action].Why; got != provisioner.RestoreRunning {
			t.Errorf("the interface shows %s blocked as %q, want %q", action, got, provisioner.RestoreRunning)
		}
	}
	scaled, resumed := old.DeepCopy(), old.DeepCopy()
	three := int32(3)
	scaled.Spec.Topology.ControlPlane.Replicas = &three
	resumed.Spec.Paused = nil
	for name, tc := range map[string]struct {
		body string
		want *clusterv1.Cluster
	}{
		"a scale":  {`{"controlPlaneReplicas":3}`, scaled},
		"a resume": {`{"paused":false}`, resumed},
	} {
		rec := b.do("PATCH", "/api/clusters/default/one", tc.body)
		expect(t, rec, http.StatusConflict)
		if !strings.Contains(rec.Body.String(), provisioner.BusyRefusal(provisioner.RestoreRunning)) {
			t.Errorf("%s: the interface says %s", name, rec.Body)
		}
		if _, err := v.ValidateUpdate(t.Context(), old, tc.want); err == nil || !strings.Contains(err.Error(), provisioner.BusyRefusal(provisioner.RestoreRunning)) {
			t.Errorf("%s: admission says %v", name, err)
		}
	}
	expect(t, b.do("PATCH", "/api/clusters/default/one", `{"paused":true}`), http.StatusOK)
}

func TestInterfaceAndAdmissionBothRefuseARestoreDuringATalosUpgrade(t *testing.T) {
	t.Parallel()
	old := noted(provisioner.TalosUpgradingAnnotation)
	h := newHarness(t, old.DeepCopy())
	v := admissionOver(t, h, old)
	if got := clusterBlocks(old, time.Now())[actionEtcdRestore].Why; got != provisioner.TalosUpgradeRunning {
		t.Errorf("the interface shows a restore blocked as %q, want %q", got, provisioner.TalosUpgradeRunning)
	}
	if got := restoreRefusal(old); got != provisioner.TalosUpgradeRunning {
		t.Errorf("the interface refuses a restore with %q", got)
	}
	asked := old.DeepCopy()
	asked.Annotations[provisioner.EtcdRestoreAnnotation] = `{"snapshot":"x.db.age","at":"2026-12-10T10:00:00Z"}`
	if _, err := v.ValidateUpdate(t.Context(), old, asked); err == nil || !strings.Contains(err.Error(), provisioner.BusyRefusal(provisioner.TalosUpgradeRunning)) {
		t.Errorf("admission says %v", err)
	}
}
