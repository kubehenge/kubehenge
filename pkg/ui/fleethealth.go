package ui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const fleetHealthItems = 3

const fleetHealthPods = 5

const fleetHealthShared = 10 * time.Second

type fleetHealthView struct {
	Namespace   string          `json:"namespace"`
	Name        string          `json:"name"`
	Location    string          `json:"location,omitempty"`
	Read        time.Time       `json:"read"`
	Verdict     string          `json:"verdict"`
	Workload    string          `json:"workload,omitempty"`
	Attention   []attentionView `json:"attention"`
	More        int             `json:"more,omitempty"`
	Silenced    *silenceView    `json:"silenced,omitempty"`
	Problems    int             `json:"problems,omitempty"`
	FailingPods int             `json:"failingPods,omitempty"`
	Failing     []attentionView `json:"failing,omitempty"`
	MorePods    int             `json:"morePods,omitempty"`
	Backups     *fleetBackups   `json:"backups,omitempty"`
}

type fleetBackups struct {
	Last *time.Time `json:"last,omitempty"`
}

func (s *Server) fleetHealth(w http.ResponseWriter, r *http.Request, u user) {
	shown, ok := s.shownClusters(w, r, u)
	if !ok {
		return
	}
	keys := make([]string, len(shown))
	for i, c := range shown {
		keys[i] = clusterKey(c.Namespace, c.Name)
	}
	who, set := u.ticket.Username, strings.Join(keys, "\x00")
	read := func(ctx context.Context) fleetRead { return fleetRead{set: set, views: s.readFleet(ctx, u, shown)} }
	got, err := s.fleet.get(r.Context(), who, fleetHealthShared, s.now, read)
	if err == nil && got.set != set {
		s.fleet.drop(who)
		got, err = s.fleet.get(r.Context(), who, fleetHealthShared, s.now, read)
	}
	if err != nil {
		return
	}
	writeJSON(w, http.StatusOK, got.views)
}

type fleetRead struct {
	set   string
	views []*fleetHealthView
}

func (s *Server) readFleet(ctx context.Context, u user, shown []*clusterv1.Cluster) []*fleetHealthView {
	out := make([]*fleetHealthView, len(shown))
	inParallel(len(shown), func(i int) {
		c := shown[i]
		key := c.Namespace + "/" + c.Name + "/" + string(c.UID)
		shared, err := s.health.get(ctx, key, fleetHealthFresh, s.now, func(ctx context.Context) healthView {
			return s.readHealth(ctx, u.kube, c, u.namespaces)
		})
		if err != nil {
			return
		}
		v := shared
		v.Attention = slices.Clone(shared.Attention)
		pool, poolErr := s.clusterPool(c)
		if on, onErr := s.onCluster(ctx, c); poolErr == nil && onErr == nil {
			s.addOfflineNodes(on, u, pool, &v)
			s.addCrowding(on, u, c, pool, &v)
			s.addNodeClocks(on, u, pool, &v)
		}
		sil := readSilences(ctx, u.kube, c, s.now())
		sil.apply(c, &v)
		out[i] = summed(c, &v)
		if location, err := provisioner.LocationOf(c); err == nil && added(location) {
			out[i].Location = location
		}
		out[i].Silenced = sil.cluster
	})

	result := []*fleetHealthView{}
	for _, v := range out {
		if v != nil {
			result = append(result, v)
		}
	}
	slices.SortFunc(result, func(a, b *fleetHealthView) int {
		if n := strings.Compare(a.Namespace, b.Namespace); n != 0 {
			return n
		}
		return strings.Compare(a.Name, b.Name)
	})
	return result
}

func summed(c *clusterv1.Cluster, v *healthView) *fleetHealthView {
	items := slices.DeleteFunc(slices.Clone(v.Attention), func(a attentionView) bool { return a.Silenced != nil })
	pods := 0
	if slices.ContainsFunc(items, func(a attentionView) bool { return a.Section == sectionPods && a.Severity != severityProgress }) {
		for i := range v.Pods.Items {
			if v.Pods.Items[i].Severity != severityProgress {
				pods++
			}
		}
	}
	var failing []attentionView
	for i := range items {
		if items[i].Pod != nil && items[i].Severity != severityProgress && len(failing) < fleetHealthPods {
			failing = append(failing, items[i])
		}
	}
	items = slices.DeleteFunc(items, func(a attentionView) bool { return a.Section == sectionPods })
	problems := 0
	for i := range items {
		if items[i].Severity != severityProgress {
			problems++
		}
	}
	more := 0
	if len(items) > fleetHealthItems {
		more = len(items) - fleetHealthItems
		items = items[:fleetHealthItems]
	}
	return &fleetHealthView{
		Namespace:   c.Namespace,
		Name:        c.Name,
		Read:        v.Read,
		Verdict:     v.Verdict,
		Workload:    v.Workload,
		Attention:   slices.Clone(items),
		More:        more,
		Problems:    problems,
		FailingPods: pods,
		Failing:     failing,
		MorePods:    pods - len(failing),
		Backups:     v.backups,
	}
}

func (s *Server) shownClusters(w http.ResponseWriter, r *http.Request, u user) ([]*clusterv1.Cluster, bool) {
	var list clusterv1.ClusterList
	if err := u.kube.List(r.Context(), &list); err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	all, err := s.Accounts.AllPrivileges(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, false
	}
	views, err := s.visibleClusters(r.Context(), u, list.Items, all)
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, false
	}
	seen := visibleKeys(views)
	shown := []*clusterv1.Cluster{}
	for i := range list.Items {
		if c := &list.Items[i]; seen[clusterKey(c.Namespace, c.Name)] {
			shown = append(shown, c)
		}
	}
	return shown, true
}
