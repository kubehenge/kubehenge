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

// settlingQuiet is how long the events of a node that is not Ready yet, or is going, must have
// stopped before they fold. A Ready node folds what stopped within settling of its becoming Ready.
const settlingQuiet = time.Minute

const (
	// metricsServer is what the metrics server's pods are labelled with.
	metricsServer = "metrics-server"
	// sourceMixed is a folded line made of events from both clusters.
	sourceMixed = "mixed"
	// preflightReason is Cluster API's wait for a joining machine, which it repeats until the
	// machine has a node.
	preflightReason = "ControlPlaneUnhealthy"
	// nodeRefReason is Cluster API's event whose message is only the node's name.
	nodeRefReason = "SuccessfulSetNodeRef"
)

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
}

// state is how a folded line says where the node stands.
func (n *settlingNode) state() string {
	switch {
	case n.removed:
		return "node removed"
	case n.leaving:
		return "node leaving"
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
	// nodeRefNames are the names a node reference event only repeats.
	nodeRefNames map[string]bool
	machines     []string
}

// newcomer is a node created within the events' window, or nil for an older one.
func newcomer(n *corev1.Node, now time.Time) *settlingNode {
	if n.CreationTimestamp.Time.Before(now.Add(-eventWindow)) {
		return nil
	}
	sn := &settlingNode{name: n.Name}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			sn.settledAt = cmp.Or(c.LastTransitionTime.Time, n.CreationTimestamp.Time).Add(settling)
		}
	}
	return sn
}

func newSettlingNodes(m *managementRead, wl *workloadRead, now time.Time) *settlingNodes {
	s := &settlingNodes{
		now: now, byName: map[string]*settlingNode{}, live: map[string]bool{}, podNode: map[string]string{},
		nodeRefNames: map[string]bool{}, read: wl.skipped == "" && wl.connectErr == nil && wl.nodesErr == nil,
	}
	nodes := make(map[string]*corev1.Node, len(wl.nodes))
	for i := range wl.nodes {
		nodes[wl.nodes[i].Name] = &wl.nodes[i]
		s.live[wl.nodes[i].Name] = true
	}
	for i := range wl.pods {
		p := &wl.pods[i]
		s.podNode[p.Namespace+"/"+p.Name] = p.Spec.NodeName
		if p.Labels["k8s-app"] == metricsServer || p.Labels["app.kubernetes.io/name"] == metricsServer {
			s.metricNode = append(s.metricNode, p.Spec.NodeName)
		}
	}
	for i := range m.machines {
		mc := &m.machines[i]
		name := cmp.Or(mc.Status.NodeRef.Name, mc.Name)
		s.nodeRefNames[name] = true
		var sn *settlingNode
		switch {
		case !mc.DeletionTimestamp.IsZero() || mc.Status.Phase == string(clusterv1.MachinePhaseDeleting):
			sn = &settlingNode{leaving: true}
		case nodes[name] != nil:
			sn = newcomer(nodes[name], now)
		case mc.Status.NodeRef.Name == "" && !mc.CreationTimestamp.Time.Before(now.Add(-eventWindow)):
			sn = &settlingNode{}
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
	return s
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
	case o.Kind == "Pod":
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

// fold finds the node an event that last happened at last is the noise of.
func (s *settlingNodes) fold(source string, e *corev1.Event, last time.Time) (*settlingNode, bool) {
	progress := source == sourceManagement && e.Reason == preflightReason
	for _, name := range s.concerned(source, e) {
		if n := s.lookup(name); n != nil && n.folds(last, s.now, progress) {
			return n, true
		}
	}
	return nil, false
}

// plain says an event whose message only repeats a name in a phrase.
func (s *settlingNodes) plain(source string, e *corev1.Event) *corev1.Event {
	if source != sourceManagement || e.Reason != nodeRefReason || !s.nodeRefNames[strings.TrimSpace(e.Message)] {
		return e
	}
	plain := *e
	plain.Message = "Node linked"
	return &plain
}

// settledGroup is the events that fold into one line of a node.
type settledGroup struct {
	node   *settlingNode
	events eventMerge
}

// view is the folded line, with the events it holds newest first.
func (g *settledGroup) view() eventView {
	v := eventView{Type: corev1.EventTypeNormal, Reason: "Start-up", Object: "Node " + g.node.name}
	if g.node.leaving || g.node.removed {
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
	what := "start-up events"
	if v.Reason == "Removal" {
		what = "events"
	}
	if v.Count == 1 {
		what = strings.TrimSuffix(what, "s")
	}
	v.Message = fmt.Sprintf("%d %s, %s", v.Count, what, g.node.state())
	return v
}
