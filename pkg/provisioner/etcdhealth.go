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

const EtcdHealthName = "kubehenge-etcd-health"

const EtcdHealthKey = "health"

const ManagementEtcdName = "management"

type EtcdMemberHealth struct {
	Machine string `json:"machine"`
	Node    string `json:"node,omitempty"`
	Healthy bool   `json:"healthy"`
	Reason  string `json:"reason,omitempty"`
}

type EtcdSet struct {
	Cluster string             `json:"cluster"`
	Members []EtcdMemberHealth `json:"members"`
}

func (s *EtcdSet) Healthy() int {
	n := 0
	for i := range s.Members {
		if s.Members[i].Healthy {
			n++
		}
	}
	return n
}

type EtcdHealth struct {
	Checked  time.Time `json:"checked"`
	Nodes    []string  `json:"nodes,omitempty"`
	Clusters []EtcdSet `json:"clusters"`
}

func ParseEtcdHealth(cm *corev1.ConfigMap) (EtcdHealth, error) {
	var h EtcdHealth
	if err := json.Unmarshal([]byte(cm.Data[EtcdHealthKey]), &h); err != nil {
		return EtcdHealth{}, fmt.Errorf("%s: %w", EtcdHealthName, err)
	}
	return h, nil
}

func ReadEtcdHealth(ctx context.Context, r client.Reader, namespace string) (EtcdHealth, bool, error) {
	return ReadEtcdHealthOf(ctx, r, namespace, "")
}

// ReadEtcdHealthOf is ReadEtcdHealth for the clusters on a further Proxmox VE.
func ReadEtcdHealthOf(ctx context.Context, r client.Reader, namespace, location string) (EtcdHealth, bool, error) {
	cm := &corev1.ConfigMap{}
	err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: atLocation(EtcdHealthName, location)}, cm)
	if apierrors.IsNotFound(err) {
		return EtcdHealth{}, false, nil
	}
	if err != nil {
		return EtcdHealth{}, false, fmt.Errorf("reading %s: %w", EtcdHealthName, err)
	}
	h, err := ParseEtcdHealth(cm)
	return h, err == nil, err
}

const EtcdHealthStale = 3 * time.Minute

const EtcdHealthUnseen = time.Duration(math.MaxInt64)

type EtcdHealthSeen struct {
	mu      sync.Mutex
	checked time.Time
	seen    time.Time
	changed bool
}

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

func majority(n int) int { return n/2 + 1 }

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

func bareName(cluster string) string {
	_, name, found := strings.Cut(cluster, "/")
	if !found {
		return cluster
	}
	return name
}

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

type RebootAnswer struct {
	Node    string `json:"node"`
	Ready   bool   `json:"ready"`
	Blocker string `json:"blocker,omitempty"`
	Note    string `json:"note,omitempty"`
	Unknown bool   `json:"unknown,omitempty"`
	// Location is set for a node of a further Proxmox VE.
	Location string `json:"location,omitempty"`
}

type RebootReadiness struct {
	Checked time.Time      `json:"checked"`
	Ready   bool           `json:"ready"`
	Blocker string         `json:"blocker,omitempty"`
	Nodes   []RebootAnswer `json:"nodes"`
}

// Add puts the Proxmox VE nodes of a further location after the others.
func (r *RebootReadiness) Add(location string, other *RebootReadiness) {
	for _, a := range other.Nodes {
		a.Location = location
		r.Nodes = append(r.Nodes, a)
	}
	if r.Ready && !other.Ready {
		r.Ready, r.Blocker = false, "Proxmox VE "+location+": "+other.Blocker
	}
}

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

func (r *RebootReadiness) Refuse(why string) {
	r.Ready, r.Blocker = false, why
	for i := range r.Nodes {
		r.Nodes[i] = RebootAnswer{Node: r.Nodes[i].Node, Blocker: why, Unknown: true}
	}
}

func (r *RebootReadiness) For(node string) RebootAnswer {
	if node == "" {
		return RebootAnswer{Ready: r.Ready, Blocker: r.Blocker}
	}
	i := slices.IndexFunc(r.Nodes, func(a RebootAnswer) bool { return a.Node == node && !a.Ready })
	if i < 0 {
		i = slices.IndexFunc(r.Nodes, func(a RebootAnswer) bool { return a.Node == node })
	}
	if i < 0 {
		return RebootAnswer{Node: node, Blocker: "Proxmox VE node " + node + " holds none of Kubehenge's control planes, or is not in the cluster."}
	}
	return r.Nodes[i]
}

func ManagementEtcd(ctx context.Context, r client.Reader, placed map[string]string) (EtcdSet, error) {
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes, client.HasLabels{"node-role.kubernetes.io/control-plane"}); err != nil {
		return EtcdSet{}, fmt.Errorf("listing the management cluster's control-plane nodes: %w", err)
	}
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(metav1.NamespaceSystem)); err != nil {
		return EtcdSet{}, fmt.Errorf("listing the management cluster's apiserver pods: %w", err)
	}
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
