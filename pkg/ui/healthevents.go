package ui

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// changeSettling is how long after a node turns Ready its workloads keep failing probes and
// attaching volumes while they move to it and restart.
const changeSettling = 5 * time.Minute

// settlingQuiet is how long the events of a node that is not Ready yet, or is going, must have
// stopped before they fold. A Ready node folds what stopped within settling of its becoming Ready.
const settlingQuiet = time.Minute

const (
	// metricsServer is what the metrics server's pods are labelled with, as k3s, kubeadm and Talos
	// have it. RKE2 ships it as rke2MetricsServer.
	metricsServer     = "metrics-server"
	rke2MetricsServer = "rke2-metrics-server"
	// sourceMixed is a folded line made of events from both clusters.
	sourceMixed = "mixed"
	// preflightReason is Cluster API's wait for a joining machine, which it repeats until the
	// machine has a node.
	preflightReason = "ControlPlaneUnhealthy"
	// nodeRefReason is Cluster API's event whose message is only the node's name.
	nodeRefReason = "SuccessfulSetNodeRef"
	// volumesDetachedReason and topologyCreateReason are Cluster API's progress while a change
	// replaces machines and their templates.
	volumesDetachedReason = "NodeVolumesDetached"
	topologyCreateReason  = "TopologyCreate"
)

// metricsServerLabels are the labels a distribution's metrics server pods carry their name in.
const (
	appName = "app"
	podKind = "Pod"
)

var metricsServerLabels = []string{"k8s-app", appName, "app.kubernetes.io/name"}

// changeReasons are the Cluster API events that fold into a change's line while it runs.
var changeReasons = []string{
	nodeRefReason, volumesDetachedReason, topologyCreateReason,
	"TopologyUpdate", "SuccessfulCreate", "SuccessfulDelete", "SuccessfulScale", "SuccessfulDrainNode",
}

// metricsReasons are the events of a HorizontalPodAutoscaler that cannot read metrics. No object
// ties one to a node, so they fold with the node of the metrics server's pod.
var metricsReasons = []string{"FailedGetResourceMetric", "FailedGetContainerResourceMetric", "FailedComputeMetricsReplicas"}

// nodeNotFound is how a controller names a node that is gone, as the EndpointSlice controller does
// in an event about a Service. Nothing else names that node once it is deleted.
var nodeNotFound = regexp.MustCompile("(?i)node \"?([^\"\\s]+)\"? not found")

// settlingNode is a node that joined within the last hour, is leaving or has gone.
type settlingNode struct {
	name string
	// settledAt is when the node has been Ready for settling. Zero while it is not Ready.
	settledAt        time.Time
	leaving, removed bool
	// since is when the node or its machine began coming or going.
	since time.Time
	// change marks the line of the whole change, not of one node.
	change bool
}

// state is how a folded line says where the node stands.
func (n *settlingNode) state(now time.Time) string {
	switch {
	case n.removed:
		return "node removed"
	case n.leaving:
		return "node leaving"
	case n.settledAt.After(now):
		return "settling"
	case !n.settledAt.IsZero():
		return "settled"
	default:
		return "joining"
	}
}

// folds tells whether an event that last happened at last is noise of the node. A wait that is
// only progress, such as Cluster API's, folds for as long as the node is coming up.
func (n *settlingNode) folds(last, now time.Time, progress bool) bool {
	switch {
	case !n.settledAt.IsZero():
		return !last.After(n.settledAt)
	case progress && !n.leaving && !n.removed:
		return true
	default:
		return !last.After(now.Add(-settlingQuiet))
	}
}

// settlingNodes are the nodes whose events may fold, read from the objects the page has.
type settlingNodes struct {
	now time.Time
	// byName holds each machine by its node's name and its own.
	byName map[string]*settlingNode
	live   map[string]bool
	// read says the cluster's nodes were read, so one that is not there has gone.
	read       bool
	podNode    map[string]string
	metricNode []string
	// change is the stretch from the first node coming or going to the last one settling, nil
	// when no node is.
	change *settlingNode
	// nodeRefNames are the names a node reference event only repeats.
	nodeRefNames map[string]bool
	machines     []string
}

// newcomer is a node created within the events' window, or nil for an older one.
func newcomer(n *corev1.Node, now time.Time) *settlingNode {
	if n.CreationTimestamp.Time.Before(now.Add(-eventWindow)) {
		return nil
	}
	sn := &settlingNode{name: n.Name, since: n.CreationTimestamp.Time}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			sn.settledAt = cmp.Or(c.LastTransitionTime.Time, n.CreationTimestamp.Time).Add(changeSettling)
		}
	}
	return sn
}

func (s *settlingNodes) readPods(pods []corev1.Pod) {
	for i := range pods {
		p := &pods[i]
		s.podNode[p.Namespace+"/"+p.Name] = p.Spec.NodeName
		for _, key := range metricsServerLabels {
			if v := p.Labels[key]; v == metricsServer || v == rke2MetricsServer {
				s.metricNode = append(s.metricNode, p.Spec.NodeName)
				break
			}
		}
	}
}

func newSettlingNodes(c *clusterv1.Cluster, m *managementRead, wl *workloadRead, now time.Time) *settlingNodes {
	s := &settlingNodes{
		now: now, byName: map[string]*settlingNode{}, live: map[string]bool{}, podNode: map[string]string{},
		nodeRefNames: map[string]bool{}, read: wl.skipped == "" && wl.connectErr == nil && wl.nodesErr == nil,
	}
	nodes := make(map[string]*corev1.Node, len(wl.nodes))
	for i := range wl.nodes {
		nodes[wl.nodes[i].Name] = &wl.nodes[i]
		s.live[wl.nodes[i].Name] = true
	}
	s.readPods(wl.pods)
	for i := range m.machines {
		mc := &m.machines[i]
		name := cmp.Or(mc.Status.NodeRef.Name, mc.Name)
		s.nodeRefNames[name] = true
		var sn *settlingNode
		switch {
		case !mc.DeletionTimestamp.IsZero() || mc.Status.Phase == string(clusterv1.MachinePhaseDeleting):
			sn = &settlingNode{leaving: true, since: now}
			if mc.DeletionTimestamp != nil {
				sn.since = mc.DeletionTimestamp.Time
			}
		case nodes[name] != nil:
			sn = newcomer(nodes[name], now)
		case mc.Status.NodeRef.Name == "" && !mc.CreationTimestamp.Time.Before(now.Add(-eventWindow)):
			sn = &settlingNode{since: mc.CreationTimestamp.Time}
		}
		if sn != nil {
			sn.name = name
			s.byName[name], s.byName[mc.Name] = sn, sn
			s.machines = append(s.machines, mc.Name)
		}
	}
	for name, n := range nodes {
		if _, ok := s.byName[name]; !ok {
			if sn := newcomer(n, now); sn != nil {
				s.byName[name] = sn
			}
		}
	}
	s.findChange(c)
	return s
}

// findChange finds the stretch the settling nodes make, from the change the user made when there
// was one. It runs until now while a node is not
// settled, and for changeSettling after the last one turned Ready.
func (s *settlingNodes) findChange(c *clusterv1.Cluster) {
	var since, until time.Time
	open := false
	for _, n := range s.byName {
		if since.IsZero() || n.since.Before(since) {
			since = n.since
		}
		open = open || n.settledAt.IsZero()
		if n.settledAt.After(until) {
			until = n.settledAt
		}
	}
	if since.IsZero() {
		return
	}
	if rec, ok := recentChange(c, s.now); ok && rec.At.Before(since) {
		since = rec.At
	}
	if open {
		until = s.now.Add(changeSettling)
	}
	s.change = &settlingNode{change: true, since: since, settledAt: until}
}

// lookup is the node of a name, a removed one when the cluster has no such node any more.
func (s *settlingNodes) lookup(name string) *settlingNode {
	switch {
	case name == "":
		return nil
	case s.byName[name] != nil:
		return s.byName[name]
	case s.read && !s.live[name]:
		return &settlingNode{name: name, removed: true}
	default:
		return nil
	}
}

// concerned are the names of the nodes an event is about.
func (s *settlingNodes) concerned(source string, e *corev1.Event) []string {
	o := e.InvolvedObject
	if source == sourceManagement {
		if e.Reason != preflightReason {
			return nil
		}
		return slices.DeleteFunc(slices.Clone(s.machines), func(name string) bool { return !namesIn(e.Message, name) })
	}
	var names []string
	switch {
	case o.Kind == "Node":
		names = append(names, o.Name)
	case o.Kind == podKind:
		names = append(names, s.podNode[o.Namespace+"/"+o.Name])
	case o.Kind == "HorizontalPodAutoscaler" && slices.Contains(metricsReasons, e.Reason):
		names = append(names, s.metricNode...)
	}
	names = append(names, e.Source.Host, e.ReportingInstance)
	if found := nodeNotFound.FindStringSubmatch(e.Message); found != nil {
		names = append(names, found[1])
	}
	return names
}

// namesIn tells whether text holds name as a whole word.
func namesIn(text, name string) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(name)
		if (start == 0 || !nameByte(text[start-1])) && (end == len(text) || !nameByte(text[end])) {
			return true
		}
		from = end
	}
}

func nameByte(b byte) bool {
	return b == '-' || b == '.' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// ofChange tells whether an event is a pod's warning or Cluster API's progress, which a change
// causes anywhere in the cluster.
func ofChange(source string, e *corev1.Event) bool {
	if source == sourceManagement {
		return slices.Contains(changeReasons, e.Reason)
	}
	return e.InvolvedObject.Kind == podKind
}

// fold finds the node, or the change, an event that last happened at last is the noise of.
func (s *settlingNodes) fold(source string, e *corev1.Event, last time.Time) (*settlingNode, bool) {
	progress := source == sourceManagement && e.Reason == preflightReason
	for _, name := range s.concerned(source, e) {
		if n := s.lookup(name); n != nil && n.folds(last, s.now, progress) {
			return n, true
		}
	}
	if c := s.change; c != nil && ofChange(source, e) && !last.Before(c.since) && !last.After(c.settledAt) {
		return c, true
	}
	return nil, false
}

// plain gives Cluster API's controller wording a short label.
func (s *settlingNodes) plain(source string, e *corev1.Event) *corev1.Event {
	label := ""
	switch {
	case source != sourceManagement:
	case e.Reason == nodeRefReason && s.nodeRefNames[strings.TrimSpace(e.Message)]:
		label = "Node linked"
	case e.Reason == volumesDetachedReason:
		label = "Volumes detached"
	case e.Reason == topologyCreateReason && strings.HasSuffix(e.Message, "(template rotation)"):
		label = "Template replaced"
	default:
		return e
	}
	if label == "" {
		return e
	}
	plain := *e
	plain.Message = label
	return &plain
}

// settledGroup is the events that fold into one line of a node.
type settledGroup struct {
	node   *settlingNode
	events eventMerge
}

// view is the folded line, with the events it holds newest first.
func (g *settledGroup) view(now time.Time) eventView {
	v := eventView{Type: corev1.EventTypeNormal, Reason: "Start-up", Object: "Node " + g.node.name}
	switch {
	case g.node.change:
		v.Reason, v.Object = "Change", "Cluster"
	case g.node.leaving || g.node.removed:
		v.Reason = "Removal"
	}
	for _, e := range g.events {
		v.Folded = append(v.Folded, *e)
		v.Count += e.Count
		switch {
		case v.Source == "":
			v.Source = e.Source
		case v.Source != e.Source:
			v.Source = sourceMixed
		}
		if e.Last.After(v.Last) {
			v.Last = e.Last
		}
	}
	slices.SortFunc(v.Folded, func(x, y eventView) int { return cmp.Or(y.Last.Compare(x.Last), strings.Compare(x.Object, y.Object)) })
	what := "events"
	if v.Reason == "Start-up" {
		what = "start-up events"
	}
	if v.Count == 1 {
		what = strings.TrimSuffix(what, "s")
	}
	v.Message = fmt.Sprintf("%d %s, %s", v.Count, what, g.node.state(now))
	return v
}
