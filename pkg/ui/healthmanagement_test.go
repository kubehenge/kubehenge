package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// A management cluster without a control-plane provider serves none of its kinds. The health read
// carries on without that object instead of failing the control-plane section.
func TestReadControlPlaneSkipsAKindNoProviderServes(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	kube := ctrlfake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(meta.NewDefaultRESTMapper(nil)).Build()
	c := &clusterv1.Cluster{}
	c.Namespace, c.Name = "default", "one"
	c.Spec.ControlPlaneRef = clusterv1.ContractVersionedObjectReference{
		APIGroup: "controlplane.cluster.x-k8s.io", Kind: "RKE2ControlPlane", Name: "one-control-plane",
	}
	m := readManagement(t.Context(), kube, c)
	if m.controlPlaneErr != nil || m.controlPlane != nil {
		t.Errorf("control plane read as %v, %v, want neither", m.controlPlane, m.controlPlaneErr)
	}
	if got := m.failures(); len(got) != 0 {
		t.Errorf("failed reads %v, want none", got)
	}
}

func testRelease(ready, status string, since time.Time, removing *time.Time) unstructured.Unstructured {
	u := unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"releaseName": "headlamp", "version": "1.0.0"},
		"status": map[string]any{"status": status, "conditions": []any{map[string]any{
			"type": "Ready", "status": ready, "message": "chart not found", "lastTransitionTime": since.Format(time.RFC3339),
		}}},
	}}
	u.SetName("one-headlamp-r1")
	if removing != nil {
		ts := metav1.NewTime(*removing)
		u.SetDeletionTimestamp(&ts)
	}
	return u
}

func addonItems(releases ...unstructured.Unstructured) []attentionView {
	var a attention
	c := &clusterv1.Cluster{}
	c.Name = "one"
	addonsSection(c, &managementRead{releases: releases}, healthNow, &a)
	return a
}

var healthNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func TestAddonRemovedForLongWarnsWithTheHint(t *testing.T) {
	t.Parallel()
	young, old := healthNow.Add(-time.Minute), healthNow.Add(-20*time.Minute)
	got := addonItems(testRelease("True", "deployed", old, &young))
	if len(got) != 1 || got[0].What != "Add-on headlamp being removed" || got[0].Severity != severityProgress {
		t.Errorf("a removal of a minute: %+v, want progress", got)
	}
	got = addonItems(testRelease("True", "deployed", old, &old))
	if len(got) != 1 || got[0].Severity != severityWarning || !strings.Contains(got[0].Message, "kubectl describe helmreleaseproxy one-headlamp-r1") {
		t.Errorf("a removal of 20 minutes: %+v, want a warning naming kubectl describe", got)
	}
}

func TestAddonNeverStartingWarnsAfterFifteenMinutes(t *testing.T) {
	t.Parallel()
	got := addonItems(testRelease("False", "pending-install", healthNow.Add(-5*time.Minute), nil))
	if len(got) != 1 || got[0].Severity != severityProgress {
		t.Errorf("five minutes: %+v, want progress", got)
	}
	got = addonItems(testRelease("False", "pending-install", healthNow.Add(-16*time.Minute), nil))
	if len(got) != 1 || got[0].Severity != severityWarning || !strings.Contains(got[0].Message, "Retries by itself") ||
		!strings.Contains(got[0].Message, "kubectl describe helmreleaseproxy one-headlamp-r1") {
		t.Errorf("sixteen minutes: %+v, want a warning with the hint", got)
	}
}

func TestAddonFailedRowNamesTheCommand(t *testing.T) {
	t.Parallel()
	got := addonItems(testRelease("False", "failed", healthNow.Add(-time.Minute), nil))
	if len(got) != 1 || got[0].Severity != severityError || !strings.Contains(got[0].Message, "kubectl describe helmreleaseproxy one-headlamp-r1") {
		t.Errorf("a failed release: %+v, want the hint", got)
	}
}

func TestClusterResourcesNotAppliedWarnsAfterFiveMinutes(t *testing.T) {
	t.Parallel()
	set := func(since time.Time) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ResourcesApplied", "status": "False", "message": "applying Secret one-calico failed", "lastTransitionTime": since.Format(time.RFC3339),
		}}}}}
	}
	var a attention
	resourcesAttention(set(healthNow.Add(-2*time.Minute)), healthNow, &a)
	if len(a) != 0 {
		t.Errorf("two minutes: %+v, want nothing", a)
	}
	resourcesAttention(set(healthNow.Add(-6*time.Minute)), healthNow, &a)
	if len(a) != 1 || a[0].Severity != severityWarning || a[0].Message != "applying Secret one-calico failed" || a[0].What != "Cluster resources not applied" {
		t.Errorf("six minutes: %+v, want a warning with the message", a)
	}
	a = nil
	resourcesAttention(nil, healthNow, &a)
	if len(a) != 0 {
		t.Errorf("no resource set: %+v", a)
	}
}

var rolloutNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func rolloutMachine(name string, ready metav1.ConditionStatus) clusterv1.Machine {
	m := clusterv1.Machine{Name: name, Labels: map[string]string{clusterv1.MachineControlPlaneLabel: ""}, CreationTimestamp: metav1.NewTime(rolloutNow.Add(-time.Hour))}
	m.Status.NodeRef = clusterv1.MachineNodeReference{Name: name}
	m.Status.Conditions = []metav1.Condition{{Type: clusterv1.MachineReadyCondition, Status: ready}}
	return m
}

func deletedMachine(name string, ready metav1.ConditionStatus) clusterv1.Machine {
	m := rolloutMachine(name, ready)
	m.DeletionTimestamp = new(metav1.NewTime(rolloutNow))
	return m
}

func controlPlaneRead(machines []clusterv1.Machine, conds ...map[string]any) (*managementRead, error) {
	cp := &unstructured.Unstructured{Object: map[string]any{}}
	raw := make([]any, len(conds))
	for i, c := range conds {
		raw[i] = c
	}
	return &managementRead{controlPlane: cp, machines: machines}, unstructured.SetNestedSlice(cp.Object, raw, "status", "conditions")
}

func controlPlaneItems(t *testing.T, machines []clusterv1.Machine, conds ...map[string]any) []attentionView {
	t.Helper()
	m, err := controlPlaneRead(machines, conds...)
	if err != nil {
		t.Fatal(err)
	}
	c := &clusterv1.Cluster{Status: clusterv1.ClusterStatus{ControlPlane: &clusterv1.ClusterControlPlaneStatus{
		DesiredReplicas: new(int32(3)), UpToDateReplicas: new(int32(2)),
	}}}
	var a attention
	controlPlaneSection(c, m, rolloutNow, &a)
	return a
}

func whatsOf(items []attentionView) []string {
	whats := make([]string, 0, len(items))
	for i := range items {
		whats = append(whats, items[i].Severity+": "+items[i].What)
	}
	return whats
}

func TestControlPlaneUnknownDuringARolloutIsNotAWarning(t *testing.T) {
	t.Parallel()
	unknown := map[string]any{"type": "ControlPlaneComponentsHealthy", "status": "Unknown"}
	rolling := map[string]any{"type": "RollingOut", "status": "True"}
	if got, want := whatsOf(controlPlaneItems(t, nil, unknown, rolling)), []string{"progress: Control plane rolling out"}; !slices.Equal(got, want) {
		t.Errorf("rolling out gives %q, want %q", got, want)
	}
	if got, want := whatsOf(controlPlaneItems(t, nil, unknown)), []string{"warning: Control plane: control plane components healthy is unknown"}; !slices.Equal(got, want) {
		t.Errorf("no rollout gives %q, want %q", got, want)
	}
	failed := map[string]any{"type": "EtcdClusterHealthy", "status": "False"}
	if got := whatsOf(controlPlaneItems(t, nil, failed, rolling)); !slices.Contains(got, "warning: Control plane: etcd cluster healthy is false") {
		t.Errorf("false during a rollout gives %q, want its warning", got)
	}
}

func TestControlPlaneFalseBecauseAMachineIsLeavingIsProgress(t *testing.T) {
	t.Parallel()
	etcd := map[string]any{"type": "EtcdClusterHealthy", "status": "False"}
	leaving := []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue), deletedMachine("b", metav1.ConditionFalse)}
	if got := whatsOf(controlPlaneItems(t, leaving, etcd)); len(got) != 0 {
		t.Errorf("a machine being deleted gives %q, want nothing", got)
	}
	broken := []clusterv1.Machine{rolloutMachine("a", metav1.ConditionFalse), deletedMachine("b", metav1.ConditionFalse)}
	if got := whatsOf(controlPlaneItems(t, broken, etcd)); !slices.Equal(got, []string{"warning: Control plane: etcd cluster healthy is false"}) {
		t.Errorf("another machine not ready gives %q, want the warning", got)
	}
	joining := rolloutMachine("c", metav1.ConditionFalse)
	joining.Status.NodeRef = clusterv1.MachineNodeReference{}
	joining.CreationTimestamp = metav1.NewTime(rolloutNow.Add(-time.Minute))
	if got := whatsOf(controlPlaneItems(t, []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue), joining}, etcd)); len(got) != 0 {
		t.Errorf("a machine joining gives %q, want nothing", got)
	}
	// A new machine with its node, not ready yet, is still joining until settling has passed.
	joined := rolloutMachine("c", metav1.ConditionFalse)
	joined.Status.Conditions[0].LastTransitionTime = metav1.NewTime(rolloutNow.Add(-time.Minute))
	if got := whatsOf(controlPlaneItems(t, []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue), deletedMachine("b", metav1.ConditionTrue), joined}, etcd)); len(got) != 0 {
		t.Errorf("a machine with its node joining gives %q, want nothing", got)
	}
	joined.Status.Conditions[0].LastTransitionTime = metav1.NewTime(rolloutNow.Add(-10 * time.Minute))
	if got := whatsOf(controlPlaneItems(t, []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue), deletedMachine("b", metav1.ConditionTrue), joined}, etcd)); len(got) != 1 {
		t.Errorf("a machine not ready for 10 minutes gives %q, want the warning", got)
	}
	if got := whatsOf(controlPlaneItems(t, []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue)}, etcd)); len(got) != 1 {
		t.Errorf("no machine coming or going gives %q, want the warning", got)
	}
}

func TestControlPlaneStatusNamingAGoneMachineIsNotAWarning(t *testing.T) {
	t.Parallel()
	left := []clusterv1.Machine{rolloutMachine("new", metav1.ConditionTrue)}
	resized := map[string]any{"type": "Resized", "status": "False", "reason": "ScalingDown", "message": "Scaling down control plane to 1 replicas (actual 2)"}
	etcd := func(message string) map[string]any {
		return map[string]any{"type": "EtcdClusterHealthyCondition", "status": "False", "message": "errors found: " + message}
	}
	if got, want := whatsOf(controlPlaneItems(t, left, resized, etcd("Following machines are reporting etcd member false: old"))), []string{"progress: Control plane scaling down"}; !slices.Equal(got, want) {
		t.Errorf("a status naming a gone machine gives %q, want %q", got, want)
	}
	for _, message := range []string{
		"Following machines are reporting etcd member false: new",
		"Following machines are reporting etcd member false: new, old",
		"etcd member old does not have a corresponding machine",
		"etcd member stray does not have a corresponding machine; Following machines are reporting etcd member false: old",
	} {
		if got := whatsOf(controlPlaneItems(t, left, resized, etcd(message))); !slices.Contains(got, "warning: Control plane: etcd cluster healthy condition is false") {
			t.Errorf("%q gives %q, want its warning", message, got)
		}
	}
}

func TestControlPlaneFalseForAMomentIsProgress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		since time.Duration
		want  string
	}{
		{time.Second, "progress: Control plane: etcd cluster healthy condition is false"},
		{settling, "warning: Control plane: etcd cluster healthy condition is false"},
	} {
		etcd := map[string]any{"type": "EtcdClusterHealthyCondition", "status": "False", "lastTransitionTime": rolloutNow.Add(-tc.since).Format(time.RFC3339)}
		if got := whatsOf(controlPlaneItems(t, []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue)}, etcd)); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("false for %s gives %q, want %q", tc.since, got, tc.want)
		}
	}
}

func TestControlPlaneOutdatedMachinesBeingReplacedAreARollout(t *testing.T) {
	t.Parallel()
	ready := []clusterv1.Machine{rolloutMachine("old", metav1.ConditionTrue), rolloutMachine("new", metav1.ConditionTrue)}
	outdated := func(reason string) map[string]any {
		return map[string]any{
			"type": "MachinesSpecUpToDate", "status": "False", "reason": reason,
			"message":            "Rolling 1 replicas with outdated spec (1 replicas up to date)",
			"lastTransitionTime": rolloutNow.Add(-10 * time.Minute).Format(time.RFC3339),
		}
	}
	resized := map[string]any{"type": "Resized", "status": "False", "reason": "ScalingDown"}
	for reason, want := range map[string][]string{
		"RollingUpdateInProgress": {"progress: Control plane rolling out"},
		"SomethingElse":           {"warning: Control plane: machines spec up to date is false", "progress: Control plane scaling down"},
	} {
		if got := whatsOf(controlPlaneItems(t, ready, outdated(reason), resized)); !slices.Equal(got, want) {
			t.Errorf("reason %s gives %q, want %q", reason, got, want)
		}
	}
}

func TestControlPlaneRolloutIsOneItem(t *testing.T) {
	t.Parallel()
	items := controlPlaneItems(t, []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue), deletedMachine("b", metav1.ConditionTrue)},
		map[string]any{"type": "RollingOut", "status": "True", "message": "Rolling 2 replicas with outdated spec(2 replicas up to date)"},
		map[string]any{"type": "ScalingDown", "status": "True"},
		map[string]any{"type": "Remediating", "status": "True"},
	)
	if len(items) != 1 || items[0].What != "Control plane rolling out" || items[0].Message != "2 of 3 replaced, b draining" {
		t.Errorf("items are %+v, want one rolling out item saying 2 of 3 replaced, b draining", items)
	}
	scaling := controlPlaneItems(t, nil, map[string]any{"type": "ScalingUp", "status": "True"})
	if got := whatsOf(scaling); !slices.Equal(got, []string{"progress: Control plane scaling up"}) {
		t.Errorf("scaling alone gives %q", got)
	}
}

func TestControlPlaneConditionsOfAChangeAreExpected(t *testing.T) {
	t.Parallel()
	m, err := controlPlaneRead(nil, map[string]any{"type": "RollingOut", "status": "True"}, map[string]any{"type": "ScalingDown", "status": "True"}, map[string]any{"type": "Paused", "status": "True"})
	if err != nil {
		t.Fatal(err)
	}
	v := controlPlaneSection(&clusterv1.Cluster{}, m, rolloutNow, &attention{})
	for _, cond := range v.Conditions {
		if want := cond.Type != "Paused"; cond.Expected != want {
			t.Errorf("%s expected = %t, want %t", cond.Type, cond.Expected, want)
		}
	}
}

func TestClusterConditionsOfAChangeAreExpected(t *testing.T) {
	t.Parallel()
	conditions := func(extra ...metav1.Condition) *clusterv1.Cluster {
		c := &clusterv1.Cluster{}
		c.Status.Conditions = append([]metav1.Condition{{Type: "RollingOut", Status: metav1.ConditionTrue}, {Type: "ScalingDown", Status: metav1.ConditionTrue}}, extra...)
		return c
	}
	machines := []clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue), deletedMachine("b", metav1.ConditionFalse)}
	m, err := controlPlaneRead(machines)
	if err != nil {
		t.Fatal(err)
	}
	notReady := metav1.Condition{Type: "ControlPlaneMachinesReady", Status: metav1.ConditionFalse}
	outdated := metav1.Condition{Type: "ControlPlaneMachinesUpToDate", Status: metav1.ConditionFalse}
	available := metav1.Condition{Type: "Available", Status: metav1.ConditionFalse}
	for _, cond := range clusterConditions(conditions(notReady, outdated, available), m, rolloutNow) {
		if want := cond.Type != "Available"; cond.Expected != want {
			t.Errorf("%s expected = %t, want %t", cond.Type, cond.Expected, want)
		}
	}
	quiet, err := controlPlaneRead([]clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue)})
	if err != nil {
		t.Fatal(err)
	}
	for _, cond := range clusterConditions(&clusterv1.Cluster{Status: clusterv1.ClusterStatus{Conditions: []metav1.Condition{notReady, outdated}}}, quiet, rolloutNow) {
		if cond.Expected {
			t.Errorf("%s is expected with no change under way", cond.Type)
		}
	}
}

func TestMemoryBarSource(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	vm := &vmView{Status: "running", Memory: 8 * gib * 95 / 100, MaxMem: 8 * gib}
	used := nodeMemoryUsed([]byte(`{"items":[{"metadata":{"name":"a"},"usage":{"cpu":"90m","memory":"2Gi"}}]}`))
	node := &corev1.Node{Name: "a"}
	node.Status.Capacity = corev1.ResourceList{corev1.ResourceMemory: *resource.NewQuantity(8*gib, resource.BinarySI)}

	var joined nodeView
	fillNode(&joined, node, podSums{}, used)
	if got := memoryOf(joined.MemoryUse, vm); got == nil || got.Used != 2*gib || got.Max != 8*gib || got.Source != memoryFromCluster {
		t.Errorf("a node with metrics shows %+v, want 2 of 8 GiB from the cluster", got)
	}
	var unmetered nodeView
	fillNode(&unmetered, node, podSums{}, nil)
	if got := memoryOf(unmetered.MemoryUse, vm); got == nil || got.Used != vm.Memory || got.Source != memoryFromVM {
		t.Errorf("a cluster without metrics shows %+v, want the VM's figure", got)
	}
	if got := memoryOf(nil, vm); got == nil || got.Source != memoryFromVM {
		t.Errorf("a node not joined shows %+v, want the VM's figure", got)
	}
	if got := memoryOf(nil, &vmView{Status: "stopped", MaxMem: gib}); got != nil {
		t.Errorf("a stopped VM shows %+v, want no bar", got)
	}
}

func TestARolloutFoldsItsMachinesIntoOneItem(t *testing.T) {
	t.Parallel()
	m, err := controlPlaneRead([]clusterv1.Machine{rolloutMachine("a", metav1.ConditionTrue), deletedMachine("b", metav1.ConditionFalse)}, map[string]any{"type": "RollingOut", "status": "True"})
	if err != nil {
		t.Fatal(err)
	}
	var a attention
	nodes := nodesSection(&clusterv1.Cluster{}, m, &workloadRead{nodes: []corev1.Node{
		{Name: "a", Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}},
		{Name: "b", Spec: corev1.NodeSpec{Unschedulable: true}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}}},
	}}, rolloutNow, &a)
	if len(a) != 0 {
		t.Errorf("a rolling control plane's machines give %q, want nothing beside its own item", whatsOf(a))
	}
	if i := slices.IndexFunc(nodes.Items, func(n nodeView) bool { return n.Name == "b" }); i < 0 || !nodes.Items[i].Leaving {
		t.Errorf("the node of the deleted machine is not leaving: %+v", nodes.Items)
	}
	var b attention
	m.controlPlane = nil
	nodesSection(&clusterv1.Cluster{}, m, &workloadRead{}, rolloutNow, &b)
	if len(b) == 0 {
		t.Error("without a rollout the deleted machine gives no item")
	}
}

func TestAPoolRolloutFoldsItsMachinesIntoOneItem(t *testing.T) {
	t.Parallel()
	w := deletedMachine("w", metav1.ConditionFalse)
	delete(w.Labels, clusterv1.MachineControlPlaneLabel)
	w.Labels[clusterv1.MachineDeploymentNameLabel] = "pool"
	md := clusterv1.MachineDeployment{
		Name: "pool",
	}
	md.Spec.Replicas, md.Status.UpToDateReplicas = new(int32(2)), new(int32(1))
	for rolling, want := range map[bool]int{true: 0, false: 1} {
		md.Status.UpToDateReplicas = new(int32(2))
		if rolling {
			md.Status.UpToDateReplicas = new(int32(1))
		}
		var a attention
		nodesSection(&clusterv1.Cluster{}, &managementRead{machines: []clusterv1.Machine{w}, deployments: []clusterv1.MachineDeployment{md}}, &workloadRead{}, rolloutNow, &a)
		if len(a) != want {
			t.Errorf("rolling %t gives %q, want %d items", rolling, whatsOf(a), want)
		}
	}
}
