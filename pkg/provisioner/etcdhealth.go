package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// EtcdHealthName is the ConfigMap, beside the ClusterClasses, in which the controller records which
// etcd members of the workload clusters are healthy and on which Proxmox VE node each one runs.
const EtcdHealthName = "kubehenge-etcd-health"

// EtcdHealthKey holds the record in EtcdHealthName, as JSON.
const EtcdHealthKey = "health"

// ManagementEtcdName names the management cluster among the sets of members.
const ManagementEtcdName = "management"

// EtcdMemberHealth is whether one control-plane machine's etcd member is healthy, and where it runs.
type EtcdMemberHealth struct {
	Machine string `json:"machine"`
	// Node is the Proxmox VE node the machine's VM runs on, empty where it is not known.
	Node    string `json:"node,omitempty"`
	Healthy bool   `json:"healthy"`
	// Reason says why it is not healthy.
	Reason string `json:"reason,omitempty"`
}

// EtcdSet is the etcd members of one cluster.
type EtcdSet struct {
	// Cluster is namespace/name, or ManagementEtcdName.
	Cluster string             `json:"cluster"`
	Members []EtcdMemberHealth `json:"members"`
}

// Healthy counts the healthy members.
func (s *EtcdSet) Healthy() int {
	n := 0
	for i := range s.Members {
		if s.Members[i].Healthy {
			n++
		}
	}
	return n
}

// EtcdHealth is what the controller last saw of the workload clusters' etcd members.
type EtcdHealth struct {
	Checked time.Time `json:"checked"`
	// Nodes are the Proxmox VE nodes of the cluster.
	Nodes    []string  `json:"nodes,omitempty"`
	Clusters []EtcdSet `json:"clusters"`
}

// ParseEtcdHealth reads the record out of the ConfigMap.
func ParseEtcdHealth(cm *corev1.ConfigMap) (EtcdHealth, error) {
	var h EtcdHealth
	if err := json.Unmarshal([]byte(cm.Data[EtcdHealthKey]), &h); err != nil {
		return EtcdHealth{}, fmt.Errorf("%s: %w", EtcdHealthName, err)
	}
	return h, nil
}

// ReadEtcdHealth reads the controller's record. ok is false until it has made one.
func ReadEtcdHealth(ctx context.Context, r client.Reader, namespace string) (EtcdHealth, bool, error) {
	cm := &corev1.ConfigMap{}
	err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: EtcdHealthName}, cm)
	if apierrors.IsNotFound(err) {
		return EtcdHealth{}, false, nil
	}
	if err != nil {
		return EtcdHealth{}, false, fmt.Errorf("reading %s: %w", EtcdHealthName, err)
	}
	h, err := ParseEtcdHealth(cm)
	return h, err == nil, err
}

// EtcdHealthStale is how old the record may be before a host reboot waits for a newer one: three of
// the watch's looks.
const EtcdHealthStale = 3 * time.Minute

// EtcdHealthUnseen is the age of a record the reader has not yet seen change: unknown, so never fresh.
const EtcdHealthUnseen = time.Duration(math.MaxInt64)

// EtcdHealthSeen ages the record on the reader's own clock. The record's time is the writer's, and
// the two hosts' clocks may differ by more than EtcdHealthStale, so the age counts from when the
// reader saw the time in it change. A record the reader has not yet seen change may be a dead
// controller's, so it counts as stale: after a restart a reboot waits for the next write, at most
// one watch interval (30 seconds) later.
type EtcdHealthSeen struct {
	mu      sync.Mutex
	checked time.Time
	seen    time.Time
	changed bool
}

// Age is how long the record has stood unchanged, as of now. Until a change is seen it is
// EtcdHealthUnseen.
func (s *EtcdHealthSeen) Age(record EtcdHealth, now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !record.Checked.Equal(s.checked) || s.seen.IsZero() {
		s.changed = !s.seen.IsZero()
		s.checked, s.seen = record.Checked, now
	}
	if !s.changed {
		return EtcdHealthUnseen
	}
	return max(now.Sub(s.seen), 0)
}

// majority is how many of n etcd members make its quorum.
func majority(n int) int { return n/2 + 1 }

// RebootBlocker says why the Proxmox VE host node cannot go down now, or "" when it can. With node
// empty it asks that every member of every cluster is healthy. With a node it asks only whether
// stopping that node's members leaves each cluster a majority of healthy members, counting those
// already down anywhere. A degraded cluster with no member on the node does not block it. The answer
// names every cluster that would stop.
func RebootBlocker(sets []EtcdSet, node string) string {
	if node == "" {
		return unhealthyMember(sets)
	}
	var names []string
	var first string
	for i := range sets {
		healthy, onThis := 0, 0
		for _, m := range sets[i].Members {
			switch {
			case m.Node == node:
				if m.Healthy {
					onThis++
				}
			case m.Healthy:
				healthy++
			}
		}
		total := len(sets[i].Members)
		if onThis > 0 && healthy < majority(total) {
			if len(names) == 0 {
				first = fmt.Sprintf("Stopping %s stops cluster %s: %d of %d control-plane nodes stay up, %d needed.",
					node, bareName(sets[i].Cluster), healthy, total, majority(total))
			}
			names = append(names, bareName(sets[i].Cluster))
		}
	}
	if len(names) <= 1 {
		return first
	}
	last := len(names) - 1
	return fmt.Sprintf("Stopping %s stops clusters %s and %s.", node, strings.Join(names[:last], ", "), names[last])
}

// bareName is a cluster without its namespace, as every page names it.
func bareName(cluster string) string {
	_, name, found := strings.Cut(cluster, "/")
	if !found {
		return cluster
	}
	return name
}

// unhealthyMember names the first etcd member of any cluster that is not healthy, or is "".
func unhealthyMember(sets []EtcdSet) string {
	for i := range sets {
		for _, m := range sets[i].Members {
			if !m.Healthy {
				return fmt.Sprintf("%s: etcd member %s%s is not healthy: %s", sets[i].Cluster, m.Machine, onNodeText(m.Node), m.Reason)
			}
		}
	}
	return ""
}

func onNodeText(node string) string {
	if node == "" {
		return ""
	}
	return " on " + node
}

// RebootAnswer is whether one Proxmox VE node may go down.
type RebootAnswer struct {
	Node    string `json:"node"`
	Ready   bool   `json:"ready"`
	Blocker string `json:"blocker,omitempty"`
	// Note names a degraded cluster that does not hold this node back.
	Note string `json:"note,omitempty"`
	// Unknown is set for a node that does not answer, so that nothing can be said of it.
	Unknown bool `json:"unknown,omitempty"`
}

// RebootReadiness is the answer for the whole cluster of hosts and for each node.
type RebootReadiness struct {
	Checked time.Time `json:"checked"`
	// Ready tells whether every etcd member of every cluster is healthy.
	Ready   bool   `json:"ready"`
	Blocker string `json:"blocker,omitempty"`
	// Nodes answers for each Proxmox VE node by itself.
	Nodes []RebootAnswer `json:"nodes"`
}

// ReadyForReboot answers, from the workload clusters' record and the management cluster's members,
// whether a host reboot may begin. It is the one answer the CLI, the interface and its guard share.
// A record older than EtcdHealthStale, or none, blocks every node. age is how long the record is
// old, by the reader's own clock (EtcdHealthSeen).
func ReadyForReboot(record *EtcdHealth, haveRecord bool, management *EtcdSet, age time.Duration) RebootReadiness {
	r := RebootReadiness{Checked: record.Checked}
	nodes := slices.Clone(record.Nodes)
	sets := slices.Clone(record.Clusters)
	if management != nil {
		sets = append([]EtcdSet{*management}, sets...)
		for i := range management.Members {
			if n := management.Members[i].Node; n != "" && !slices.Contains(nodes, n) {
				nodes = append(nodes, n)
			}
		}
	}
	slices.Sort(nodes)
	var unknown string
	switch {
	case !haveRecord:
		unknown = "The clusters' etcd members are not recorded yet."
	case age == EtcdHealthUnseen:
		unknown = "Waiting for a fresh check of the etcd members."
	case age > EtcdHealthStale:
		unknown = "The clusters' etcd members were last checked " + ageWords(age) + " ago. Rebooting waits for a fresh check."
	}
	if unknown == "" && management != nil && slices.ContainsFunc(management.Members, func(m EtcdMemberHealth) bool { return m.Node == "" }) {
		unknown = "Proxmox VE does not list every management control-plane VM for the signed-in user, who may not see the management pool."
	}
	fleet := unknown
	if fleet == "" {
		fleet = RebootBlocker(sets, "")
	}
	r.Ready, r.Blocker = fleet == "", fleet
	for _, n := range nodes {
		a := RebootAnswer{Node: n, Blocker: unknown}
		if unknown == "" {
			a.Blocker = RebootBlocker(sets, n)
			if a.Blocker == "" {
				a.Note = fleet
			}
		}
		a.Ready = a.Blocker == ""
		r.Nodes = append(r.Nodes, a)
	}
	return r
}

const ageDay = 24 * time.Hour

// ageWords says a duration as a count of its largest whole unit, such as "2 hours".
func ageWords(d time.Duration) string {
	unit, count := "minute", int(d/time.Minute)
	switch {
	case d >= 2*ageDay:
		unit, count = "day", int(d/ageDay)
	case d >= time.Hour:
		unit, count = "hour", int(d/time.Hour)
	}
	if count == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", count, unit)
}

// Unanswering takes the nodes that do not answer out of the ready: nothing is known of what a
// reboot of one would break, so none is ready, and nor is the whole.
func (r *RebootReadiness) Unanswering(faults []NodeFault) {
	for i := range r.Nodes {
		node := r.Nodes[i].Node
		at := slices.IndexFunc(faults, func(f NodeFault) bool { return f.Node == node })
		if at < 0 {
			continue
		}
		its, whole := "It does not answer.", "Proxmox VE node "+node+" does not answer."
		if faults[at].CertificateFailed() {
			its, whole = "Its certificate is not trusted.", "Proxmox VE node "+node+" certificate not trusted."
		}
		r.Nodes[i] = RebootAnswer{Node: node, Blocker: its, Unknown: true}
		if r.Blocker == "" {
			r.Ready, r.Blocker = false, whole
		}
	}
}

// Refuse makes every node and the whole not ready, for a reason that stops the check itself.
func (r *RebootReadiness) Refuse(why string) {
	r.Ready, r.Blocker = false, why
	for i := range r.Nodes {
		r.Nodes[i] = RebootAnswer{Node: r.Nodes[i].Node, Blocker: why, Unknown: true}
	}
}

// For picks the answer for one node. A node outside the cluster is refused.
func (r *RebootReadiness) For(node string) RebootAnswer {
	if node == "" {
		return RebootAnswer{Ready: r.Ready, Blocker: r.Blocker}
	}
	i := slices.IndexFunc(r.Nodes, func(a RebootAnswer) bool { return a.Node == node })
	if i < 0 {
		return RebootAnswer{Node: node, Blocker: "Proxmox VE node " + node + " holds none of Kubehenge's control planes, or is not in the cluster."}
	}
	return r.Nodes[i]
}

// ManagementEtcd reads the management cluster's etcd members from its control-plane nodes. Talos
// runs etcd as a service, so a member counts as healthy when its node is Ready and its kube-apiserver
// pod is Ready, whose readiness probe includes the etcd check of the member that apiserver is
// connected to. placed says where each VM runs, by name. A member
// whose VM it lacks has no node.
func ManagementEtcd(ctx context.Context, r client.Reader, placed map[string]string) (EtcdSet, error) {
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes, client.HasLabels{"node-role.kubernetes.io/control-plane"}); err != nil {
		return EtcdSet{}, fmt.Errorf("listing the management cluster's control-plane nodes: %w", err)
	}
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(metav1.NamespaceSystem)); err != nil {
		return EtcdSet{}, fmt.Errorf("listing the management cluster's apiserver pods: %w", err)
	}
	// Static pods are named after their component and node, whatever labels the distribution gives them.
	pods.Items = slices.DeleteFunc(pods.Items, func(p corev1.Pod) bool { return !strings.HasPrefix(p.Name, "kube-apiserver-") })
	set := EtcdSet{Cluster: ManagementEtcdName}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		m := EtcdMemberHealth{Machine: n.Name, Node: placed[n.Name]}
		m.Healthy, m.Reason = managementMemberHealth(n, pods.Items)
		set.Members = append(set.Members, m)
	}
	slices.SortFunc(set.Members, func(a, b EtcdMemberHealth) int { return strings.Compare(a.Machine, b.Machine) })
	return set, nil
}

func managementMemberHealth(n *corev1.Node, pods []corev1.Pod) (bool, string) {
	ready := false
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			ready = c.Status == corev1.ConditionTrue
		}
	}
	if !ready {
		return false, "its node is not ready"
	}
	i := slices.IndexFunc(pods, func(p corev1.Pod) bool { return p.Spec.NodeName == n.Name })
	switch {
	case i < 0:
		return false, "its kube-apiserver pod is missing"
	case !podReady(&pods[i]):
		return false, "its kube-apiserver pod is not ready, which includes etcd's health"
	}
	return true, ""
}
