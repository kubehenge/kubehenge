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
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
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

// sentence is the refusal the interface answers with.
func sentence(t *testing.T, body string) string {
	t.Helper()
	var answer struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.Error == "" {
		t.Fatalf("no refusal in %s: %v", body, err)
	}
	return answer.Error
}

func TestInterfaceAndAdmissionBothRefuseAMissingTemplateInTheSameWords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	b.signIn("dev@pve")
	v := &provisioner.ClusterValidator{Hooks: &provisioner.Hooks{Reader: h.kube, ClassNamespace: "kubehenge-system", Nodes: twoNodes{}, Sites: knownNodes{}}}
	fresh := cluster("default", "two")
	if _, err := v.ValidateCreate(t.Context(), fresh); err != nil {
		t.Fatalf("the harness's new cluster does not pass admission: %v", err)
	}
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Annotations[provisioner.NodeOSTemplatesAnnotation] = "almalinux-10"
	if err := h.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ValidateCreate(t.Context(), fresh); err != nil {
		t.Fatalf("a template of the default node OS is refused: %v", err)
	}
	rocky := json.RawMessage(`{"family":"rocky","release":"10"}`)
	want := provisioner.MissingTemplate(class, "rke2", "", templates.NodeOS{Family: "rocky", Release: "10"})
	if want == "" {
		t.Fatal("the class lacks a Rocky template, and MissingTemplate says nothing")
	}

	// A new cluster on a node OS without a template.
	onRocky := strings.Replace(createBody, `"variables":{`, `"variables":{"nodeOS":`+string(rocky)+",", 1)
	rec := b.do("POST", "/api/clusters", onRocky)
	expect(t, rec, http.StatusConflict)
	if got := sentence(t, rec.Body.String()); got != want {
		t.Errorf("the interface said %q, want %q", got, want)
	}
	setVariable(fresh, "nodeOS", rocky)
	if _, err := v.ValidateCreate(t.Context(), fresh); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("admission gave %v, want a refusal saying %q", err, want)
	}

	// An existing cluster moved to it.
	old := cluster("default", "one")
	moved := old.DeepCopy()
	setVariable(moved, "nodeOS", rocky)
	if _, err := v.ValidateUpdate(t.Context(), old, moved); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("admission gave %v for a move to Rocky, want a refusal saying %q", err, want)
	}
}

// bigNodes are two nodes of 64 GiB, and thickStorage a storage that reserves a disk's whole size.
type bigNodes struct{}

func (bigNodes) OnlineNodes(context.Context) ([]provisioner.Node, error) {
	return []provisioner.Node{{Name: "pve1", CPULevel: 3, TotalBytes: 64 << 30}, {Name: "pve2", CPULevel: 3, TotalBytes: 64 << 30}}, nil
}

type thickStorage struct{ freeGiB int64 }

func (s thickStorage) Sites(context.Context) (*provisioner.Sites, error) {
	return &provisioner.Sites{Nodes: []string{"pve1", "pve2"}, Space: []pve.Storage{
		{Storage: "local-lvm", Node: "pve1", Type: "lvm", Content: []string{"images"}, Active: true, Avail: s.freeGiB << 30, Total: 400 << 30},
	}}, nil
}

func TestInterfaceAndAdmissionBothRefuseMachinesThatNeverFitInTheSameWords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sizeMachines(t, h)
	h.accounts.mu.Lock()
	h.accounts.storages = []pve.Storage{{Storage: "local-lvm", Node: "pve1", Type: "lvm", Content: []string{"images"}, Active: true, Avail: 300 << 30, Total: 400 << 30}}
	h.accounts.mu.Unlock()
	b := h.browser()
	b.signIn("dev@pve")
	v := &provisioner.ClusterValidator{Hooks: &provisioner.Hooks{Reader: h.kube, ClassNamespace: "kubehenge-system", Nodes: bigNodes{}, Sites: thickStorage{300}}}
	fresh := func(machine string) *clusterv1.Cluster {
		c := cluster("default", "two")
		three := int32(3)
		c.Spec.Topology.ControlPlane.Replicas = &three
		setVariable(c, "workerMachine", json.RawMessage(machine))
		return c
	}
	small := `{"cores":2,"memoryMiB":4096,"diskGiB":10}`
	if _, err := v.ValidateCreate(t.Context(), fresh(small)); err != nil {
		t.Fatalf("a cluster that fits is refused: %v", err)
	}
	for name, machine := range map[string]string{
		"memory": `{"cores":4,"memoryMiB":131072,"diskGiB":10}`,
		"disks":  `{"cores":4,"memoryMiB":8192,"diskGiB":200}`,
	} {
		body := strings.Replace(createBody, `"variables":{`, `"variables":{"workerMachine":`+machine+",", 1)
		rec := b.do("POST", "/api/clusters?dryRun=All", body)
		expect(t, rec, http.StatusUnprocessableEntity)
		want := sentence(t, rec.Body.String())
		if _, err := v.ValidateCreate(t.Context(), fresh(machine)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: admission gave %v, want a refusal saying %q", name, err, want)
		}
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

func TestInterfaceAndAdmissionBothRefuseARestoreDuringAKubernetesUpgrade(t *testing.T) {
	t.Parallel()
	old := cluster("default", "one")
	old.Status.Conditions = []metav1.Condition{{Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionFalse, Reason: clusterv1.ClusterTopologyReconciledClusterUpgradingReason}}
	h := newHarness(t, old.DeepCopy())
	v := admissionOver(t, h, old)
	if got := clusterBlocks(old, time.Now())[actionEtcdRestore].Why; got != provisioner.UpgradeUnderway {
		t.Errorf("the interface shows a restore blocked as %q, want %q", got, provisioner.UpgradeUnderway)
	}
	asked := old.DeepCopy()
	asked.Annotations = map[string]string{provisioner.EtcdRestoreAnnotation: `{"snapshot":"x.db.age","at":"2026-12-10T10:00:00Z"}`}
	if _, err := v.ValidateUpdate(t.Context(), old, asked); err == nil || !strings.Contains(err.Error(), provisioner.BusyRefusal(provisioner.UpgradeUnderway)) {
		t.Errorf("admission says %v", err)
	}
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
