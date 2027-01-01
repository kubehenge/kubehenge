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

const changeSettling = 5 * time.Minute

const settlingQuiet = time.Minute

const (
	metricsServer         = "metrics-server"
	rke2MetricsServer     = "rke2-metrics-server"
	sourceMixed           = "mixed"
	preflightReason       = "ControlPlaneUnhealthy"
	nodeRefReason         = "SuccessfulSetNodeRef"
	volumesDetachedReason = "NodeVolumesDetached"
	topologyCreateReason  = "TopologyCreate"
)

const (
	appName = "app"
	podKind = "Pod"
)

var metricsServerLabels = []string{"k8s-app", appName, "app.kubernetes.io/name"}

var changeReasons = []string{
	nodeRefReason, volumesDetachedReason, topologyCreateReason,
	"TopologyUpdate", "SuccessfulCreate", "SuccessfulDelete", "SuccessfulScale", "SuccessfulDrainNode",
}

var metricsReasons = []string{"FailedGetResourceMetric", "FailedGetContainerResourceMetric", "FailedComputeMetricsReplicas"}

var nodeNotFound = regexp.MustCompile("(?i)node \"?([^\"\\s]+)\"? not found")

type settlingNode struct {
	name             string
	settledAt        time.Time
	leaving, removed bool
	since            time.Time
	change           bool
}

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

type settlingNodes struct {
	now          time.Time
	byName       map[string]*settlingNode
	live         map[string]bool
	read         bool
	podNode      map[string]string
	metricNode   []string
	change       *settlingNode
	nodeRefNames map[string]bool
	machines     []string
}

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

func ofChange(source string, e *corev1.Event) bool {
	if source == sourceManagement {
		return slices.Contains(changeReasons, e.Reason)
	}
	return e.InvolvedObject.Kind == podKind
}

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

type settledGroup struct {
	node   *settlingNode
	events eventMerge
}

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
