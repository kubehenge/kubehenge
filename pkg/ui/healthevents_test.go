package ui

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

var settleNow = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func ago(d time.Duration) metav1.Time { return metav1.NewTime(settleNow.Add(-d)) }

func settleCluster() *clusterv1.Cluster {
	c := &clusterv1.Cluster{}
	c.Name, c.Namespace = "dev", "default"
	c.Spec.ControlPlaneRef.Name = "dev-cp"
	return c
}

// settleNode is a node created at born, Ready since ready, or not Ready when ready is zero.
func settleNode(name string, born, ready time.Duration) corev1.Node {
	n := corev1.Node{}
	n.Name, n.CreationTimestamp = name, ago(born)
	cond := corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastTransitionTime: ago(born)}
	if ready > 0 {
		cond.Status, cond.LastTransitionTime = corev1.ConditionTrue, ago(ready)
	}
	n.Status.Conditions = []corev1.NodeCondition{cond}
	return n
}

func settlePod(name, node string, labels map[string]string) corev1.Pod {
	p := corev1.Pod{}
	p.Namespace, p.Name, p.Labels, p.Spec.NodeName = "kube-system", name, labels, node
	return p
}

func settleEvent(kind, name, reason, message string, last time.Duration, count int32) corev1.Event {
	e := corev1.Event{Type: corev1.EventTypeWarning, Reason: reason, Message: message, Count: count, LastTimestamp: ago(last)}
	e.InvolvedObject = corev1.ObjectReference{Kind: kind, Namespace: "kube-system", Name: name}
	return e
}

// settleItems are the lines the events section shows, as "object: message".
func settleItems(m *managementRead, wl *workloadRead) ([]string, section[eventView]) {
	s := eventsSection(settleCluster(), m, wl, settleNow)
	lines := make([]string, 0, len(s.Items))
	for i := range s.Items {
		lines = append(lines, s.Items[i].Object+": "+s.Items[i].Message)
	}
	return lines, s
}

func TestEventsOfANodeThatStoppedFoldIntoOneLine(t *testing.T) {
	t.Parallel()
	nodes := []corev1.Node{settleNode("dev-md-0-x", 10*time.Minute, 8*time.Minute)}
	pods := []corev1.Pod{settlePod("calico-node-x", "dev-md-0-x", nil)}
	events := []corev1.Event{
		settleEvent("Pod", "calico-node-x", "FailedCreatePodSandBox", "plugin type=calico failed (add): stat /var/lib/calico/nodename: no such file", 9*time.Minute, 20),
		settleEvent("Node", "dev-md-0-x", "NetworkNotReady", "cni plugin not ready", 9*time.Minute, 3),
	}
	lines, s := settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: events})
	if !slices.Equal(lines, []string{"Node dev-md-0-x: 23 start-up events, settled"}) {
		t.Fatalf("lines = %q", lines)
	}
	if got := s.Items[0]; len(got.Folded) != 2 || got.Count != 23 || got.Source != sourceWorkload {
		t.Errorf("folded = %+v", got)
	}
}

func TestEventsStillRepeatingAfterTheNodeSettledStaySeparate(t *testing.T) {
	t.Parallel()
	nodes := []corev1.Node{settleNode("dev-md-0-x", 10*time.Minute, 8*time.Minute)}
	pods := []corev1.Pod{settlePod("calico-node-x", "dev-md-0-x", nil)}
	events := []corev1.Event{
		settleEvent("Pod", "calico-node-x", "FailedCreatePodSandBox", "plugin type=calico failed", 1*time.Minute, 90),
		settleEvent("Node", "dev-md-0-x", "NetworkNotReady", "cni plugin not ready", 9*time.Minute, 3),
	}
	lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: events})
	want := []string{"Pod kube-system/calico-node-x: plugin type=calico failed", "Node dev-md-0-x: 3 start-up events, settled"}
	if !slices.Equal(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
}

func TestAWarningOnAnOldNodeStays(t *testing.T) {
	t.Parallel()
	nodes := []corev1.Node{settleNode("dev-cp-old", 72*time.Hour, 72*time.Hour), settleNode("dev-md-0-x", 10*time.Minute, 8*time.Minute)}
	pods := []corev1.Pod{settlePod("web", "dev-cp-old", nil)}
	events := []corev1.Event{
		settleEvent("Pod", "web", "Unhealthy", "Readiness probe failed", 20*time.Minute, 4),
		settleEvent("Node", "dev-cp-old", "NodeNotReady", "Node dev-cp-old status is now: NodeNotReady", 9*time.Minute, 1),
	}
	lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: events})
	if len(lines) != 2 || strings.Contains(strings.Join(lines, "|"), "start-up") {
		t.Errorf("lines = %q", lines)
	}
}

func TestAStartedNodeStillComingUpFoldsOnlyWhatStopped(t *testing.T) {
	t.Parallel()
	nodes := []corev1.Node{settleNode("dev-md-0-x", 4*time.Minute, 0)}
	events := []corev1.Event{
		settleEvent("Node", "dev-md-0-x", "NetworkNotReady", "cni plugin not ready", 3*time.Minute, 5),
		settleEvent("Node", "dev-md-0-x", "InvalidDiskCapacity", "invalid capacity 0 on image filesystem", 10*time.Second, 1),
	}
	lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, events: events})
	want := []string{"Node kube-system/dev-md-0-x: invalid capacity 0 on image filesystem", "Node dev-md-0-x: 5 start-up events, joining"}
	if !slices.Equal(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
}

func TestEndpointSliceEventsOfADeletedNodeFold(t *testing.T) {
	t.Parallel()
	nodes := []corev1.Node{settleNode("dev-cp-old", 72*time.Hour, 72*time.Hour)}
	gone := settleEvent("Service", "web", "FailedToUpdateEndpointSlices", "Error updating Endpoint Slices: Node dev-md-0-y Not Found", 5*time.Minute, 6)
	again := settleEvent("Service", "api", "FailedToUpdateEndpointSlices", "Error updating Endpoint Slices: Node dev-md-0-y Not Found", 10*time.Second, 2)
	lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, events: []corev1.Event{gone, again}})
	want := []string{"Service kube-system/api: Error updating Endpoint Slices: Node dev-md-0-y Not Found", "Node dev-md-0-y: 6 events, node removed"}
	if !slices.Equal(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
	// Nodes that could not be read say nothing about which are gone.
	lines, _ = settleItems(&managementRead{}, &workloadRead{connectErr: errors.New("unreachable"), events: []corev1.Event{gone}})
	if len(lines) != 1 || strings.Contains(lines[0], "removed") {
		t.Errorf("unreadable nodes: lines = %q", lines)
	}
}

func TestAMachineLeavingFoldsItsStoppedEvents(t *testing.T) {
	t.Parallel()
	mc := clusterv1.Machine{}
	mc.Name, mc.DeletionTimestamp = "dev-md-0-z", &metav1.Time{Time: settleNow.Add(-5 * time.Minute)}
	mc.Status.NodeRef.Name = "dev-md-0-z"
	nodes := []corev1.Node{settleNode("dev-md-0-z", 72*time.Hour, 72*time.Hour)}
	pods := []corev1.Pod{settlePod("web", "dev-md-0-z", nil)}
	events := []corev1.Event{settleEvent("Pod", "web", "FailedMount", "object not registered", 3*time.Minute, 2)}
	lines, _ := settleItems(&managementRead{machines: []clusterv1.Machine{mc}}, &workloadRead{nodes: nodes, pods: pods, events: events})
	if !slices.Equal(lines, []string{"Node dev-md-0-z: 2 events, node leaving"}) {
		t.Errorf("lines = %q", lines)
	}
}

func TestMetricsEventsFoldWithTheNodeOfTheMetricsServer(t *testing.T) {
	t.Parallel()
	nodes := []corev1.Node{settleNode("dev-md-0-x", 10*time.Minute, 8*time.Minute)}
	pods := []corev1.Pod{settlePod("metrics-server-1", "dev-md-0-x", map[string]string{"k8s-app": "metrics-server"})}
	events := []corev1.Event{settleEvent("HorizontalPodAutoscaler", "web", "FailedGetResourceMetric", "no metrics returned from resource metrics API", 7*time.Minute, 30)}
	lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: events})
	if !slices.Equal(lines, []string{"Node dev-md-0-x: 30 start-up events, settled"}) {
		t.Errorf("lines = %q", lines)
	}
	// With the metrics server on an old node, the same warning is a real one.
	nodes = []corev1.Node{settleNode("dev-cp-old", 72*time.Hour, 72*time.Hour)}
	pods = []corev1.Pod{settlePod("metrics-server-1", "dev-cp-old", map[string]string{"k8s-app": "metrics-server"})}
	lines, _ = settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: events})
	if len(lines) != 1 || strings.Contains(lines[0], "start-up") {
		t.Errorf("old node: lines = %q", lines)
	}
}

func TestClusterAPIEventsReadPlainAndPreflightWaitsFoldWithTheMachine(t *testing.T) {
	t.Parallel()
	joining := clusterv1.Machine{}
	joining.Name, joining.CreationTimestamp = "dev-cp-new", ago(5*time.Minute)
	other := clusterv1.Machine{}
	other.Name, other.CreationTimestamp = "dev-cp-new2", ago(72*time.Hour)
	other.Status.NodeRef.Name = "dev-cp-new2"
	link := settleEvent("Machine", "dev-cp-new2", nodeRefReason, "dev-cp-new2", 30*time.Minute, 1)
	link.Type = corev1.EventTypeNormal
	wait := settleEvent("RKE2ControlPlane", "dev-cp", preflightReason,
		"Waiting for control plane to pass preflight checks to continue reconciliation: [machine dev-cp-new does not have a node, condition is unknown (Waiting for node to be provisioned)]", 5*time.Second, 25)
	unrelated := settleEvent("RKE2ControlPlane", "dev-cp", preflightReason, "Waiting for control plane to pass preflight checks: [machine dev-cp-other is not ready]", 5*time.Second, 2)
	m := &managementRead{machines: []clusterv1.Machine{joining, other}, events: []corev1.Event{link, wait, unrelated}}
	lines, _ := settleItems(m, &workloadRead{skipped: "not up"})
	want := []string{
		"Node dev-cp-new: 25 start-up events, joining",
		"RKE2ControlPlane dev-cp: Waiting for control plane to pass preflight checks: [machine dev-cp-other is not ready]",
		"Machine dev-cp-new2: Node linked",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
}

func TestPodWarningsInsideAChangeFoldAndALaterRepeatStays(t *testing.T) {
	t.Parallel()
	old := settleNode("dev-cp-old", 72*time.Hour, 72*time.Hour)
	pods := []corev1.Pod{settlePod("loki-0", "dev-cp-old", nil), settlePod("web", "dev-cp-old", nil)}
	probe := settleEvent("Pod", "loki-0", "Unhealthy", "Readiness probe failed: 503", 2*time.Minute, 2)
	attach := settleEvent("Pod", "loki-0", "FailedAttachVolume", "CSINode dev-md-0-x does not contain driver", 3*time.Minute, 13)
	nodeFault := settleEvent("Node", "dev-cp-old", "NodeNotReady", "Node dev-cp-old status is now: NodeNotReady", 2*time.Minute, 1)
	// The worker turned Ready 4 minutes ago, so its settle period has not passed.
	nodes := []corev1.Node{old, settleNode("dev-md-0-x", 6*time.Minute, 4*time.Minute)}
	lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: []corev1.Event{probe, attach, nodeFault}})
	want := []string{"Cluster: 15 events, settling", "Node kube-system/dev-cp-old: Node dev-cp-old status is now: NodeNotReady"}
	if !slices.Equal(lines, want) {
		t.Errorf("during: lines = %q, want %q", lines, want)
	}
	// Once the settle period has passed, a probe that keeps failing shows as itself.
	nodes = []corev1.Node{old, settleNode("dev-md-0-x", 20*time.Minute, 15*time.Minute)}
	lines, _ = settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: []corev1.Event{probe}})
	if !slices.Equal(lines, []string{"Pod kube-system/loki-0: Readiness probe failed: 503"}) {
		t.Errorf("after: lines = %q", lines)
	}
}

func TestAGroupIsSettlingUntilTheSettlePeriodHasPassed(t *testing.T) {
	t.Parallel()
	pods := []corev1.Pod{settlePod("calico-node-x", "dev-md-0-x", nil)}
	events := []corev1.Event{settleEvent("Pod", "calico-node-x", "FailedCreatePodSandBox", "plugin failed", 3*time.Minute, 2)}
	for _, tc := range []struct {
		ready time.Duration
		want  string
	}{{4 * time.Minute, "settling"}, {6 * time.Minute, "settled"}} {
		ready, want := tc.ready, tc.want
		nodes := []corev1.Node{settleNode("dev-md-0-x", 10*time.Minute, ready)}
		lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: events})
		if !slices.Equal(lines, []string{"Node dev-md-0-x: 2 start-up events, " + want}) {
			t.Errorf("ready %v ago: lines = %q", ready, lines)
		}
	}
}

func TestMetricsEventsFoldWithEachDistributionsMetricsServer(t *testing.T) {
	t.Parallel()
	for name, labels := range map[string]map[string]string{
		"rke2":    {"app": "rke2-metrics-server"},
		"k3s":     {"k8s-app": "metrics-server"},
		"kubeadm": {"app.kubernetes.io/name": "metrics-server"},
		"talos":   {"k8s-app": "metrics-server"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			nodes := []corev1.Node{settleNode("dev-md-0-x", 10*time.Minute, 8*time.Minute)}
			pods := []corev1.Pod{settlePod("metrics-server-1", "dev-md-0-x", labels)}
			events := []corev1.Event{settleEvent("HorizontalPodAutoscaler", "web", "FailedGetResourceMetric", "no metrics returned", 7*time.Minute, 3)}
			lines, _ := settleItems(&managementRead{}, &workloadRead{nodes: nodes, pods: pods, events: events})
			if !slices.Equal(lines, []string{"Node dev-md-0-x: 3 start-up events, settled"}) {
				t.Errorf("lines = %q", lines)
			}
		})
	}
}

func TestClusterAPIProgressReadsPlainAndFoldsDuringAChange(t *testing.T) {
	t.Parallel()
	drained := settleEvent("Machine", "dev-md-0-z", volumesDetachedReason, "success waiting for node volumes detaching Machine's node \"dev-md-0-z\"", 5*time.Minute, 1)
	rotated := settleEvent("Cluster", "dev", topologyCreateReason, "Created ProxmoxMachineTemplate \"clusters/b\" as a replacement for \"a\" (template rotation)", 8*time.Minute, 1)
	created := settleEvent("Cluster", "dev", topologyCreateReason, "Created InfrastructureCluster \"clusters/dev\"", 8*time.Minute, 1)
	for _, e := range []*corev1.Event{&drained, &rotated, &created} {
		e.Type = corev1.EventTypeNormal
	}
	c := settleCluster()
	rec := changeRecord{By: "u", At: settleNow.Add(-9 * time.Minute)}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	c.Annotations = map[string]string{changeAnnotation: string(raw)}
	events := []corev1.Event{drained, rotated, created}
	mc := clusterv1.Machine{}
	mc.Name, mc.CreationTimestamp = "dev-md-0-z", ago(72*time.Hour)
	mc.Status.NodeRef.Name = "dev-md-0-z"
	// With nothing settling the events stay, in plain words.
	got := eventsSection(c, &managementRead{machines: []clusterv1.Machine{mc}, events: events}, &workloadRead{skipped: "not up"}, settleNow)
	lines := make([]string, 0, len(got.Items))
	for _, it := range got.Items {
		lines = append(lines, it.Message)
	}
	slices.Sort(lines)
	if want := []string{"Created InfrastructureCluster \"clusters/dev\"", "Template replaced", "Volumes detached"}; !slices.Equal(lines, want) {
		t.Errorf("outside: lines = %q, want %q", lines, want)
	}
	// While a machine is joining they fold into the change's line.
	joining := clusterv1.Machine{}
	joining.Name, joining.CreationTimestamp = "dev-md-0-x", ago(6*time.Minute)
	got = eventsSection(c, &managementRead{machines: []clusterv1.Machine{mc, joining}, events: events}, &workloadRead{skipped: "not up"}, settleNow)
	lines = make([]string, 0, len(got.Items))
	for _, it := range got.Items {
		lines = append(lines, it.Object+": "+it.Message)
	}
	if !slices.Equal(lines, []string{"Cluster: 3 events, settling"}) {
		t.Errorf("during: lines = %q", lines)
	}
}

func TestCapiRolloutEventsFoldIntoTheChange(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"SuccessfulCreate", "SuccessfulDelete", "SuccessfulScale", "SuccessfulDrainNode", "TopologyUpdate"} {
		if !ofChange(sourceManagement, &corev1.Event{Reason: reason}) {
			t.Errorf("%s does not fold into the change", reason)
		}
	}
	if ofChange(sourceManagement, &corev1.Event{Reason: "FailedCreate"}) {
		t.Error("a failure folds into the change")
	}
}
