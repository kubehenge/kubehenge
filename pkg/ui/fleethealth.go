package ui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// fleetHealthItems is how many of a cluster's items needing attention the fleet's summary carries:
// the worst, for the rail to say why, and a few after it.
const fleetHealthItems = 3

// fleetHealthPods is how many failing pods of a cluster the fleet's summary names.
const fleetHealthPods = 5

// fleetHealthShared is how long one round of the fleet's summaries serves the same user's requests.
const fleetHealthShared = 10 * time.Second

// fleetHealthView is how one cluster stands, as its health page sums it up.
type fleetHealthView struct {
	Namespace string          `json:"namespace"`
	Name      string          `json:"name"`
	Read      time.Time       `json:"read"`
	Verdict   string          `json:"verdict"`
	Workload  string          `json:"workload,omitempty"`
	Attention []attentionView `json:"attention"`
	// More counts the items needing attention past those carried.
	More int `json:"more,omitempty"`
	// Silenced is set while the whole cluster is silenced.
	Silenced *silenceView `json:"silenced,omitempty"`
	// Problems counts all the warnings and errors, which the tab's badge shows. Progress is no problem.
	Problems int `json:"problems,omitempty"`
	// FailingPods counts workload pods, which are no part of the fields above.
	FailingPods int `json:"failingPods,omitempty"`
	// Failing names the first of those pods, and MorePods counts the rest.
	Failing  []attentionView `json:"failing,omitempty"`
	MorePods int             `json:"morePods,omitempty"`
	// Backups is absent for a cluster without backups, or whose backups could not be read.
	Backups *fleetBackups `json:"backups,omitempty"`
}

// fleetBackups is when the backup schedule last ran, absent before its first run.
type fleetBackups struct {
	Last *time.Time `json:"last,omitempty"`
}

// fleetHealth answers with the verdict and the worst items needing attention of every cluster the
// user may see, from the reads the health pages share. The user's tabs and polls within
// fleetHealthShared share one round of reads, which a write of the user's own ends.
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
		// A cluster came or went since the shared round.
		s.fleet.drop(who)
		got, err = s.fleet.get(r.Context(), who, fleetHealthShared, s.now, read)
	}
	if err != nil {
		return
	}
	writeJSON(w, http.StatusOK, got.views)
}

// fleetRead is one round of the fleet's summaries, for the clusters in set.
type fleetRead struct {
	set   string
	views []*fleetHealthView
}

// readFleet sums up each of the clusters, a few at once.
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
		// The page adds the clocks of the nodes beside the shared read, so the summary does too, or
		// its count and the page's list differ.
		v := shared
		v.Attention = slices.Clone(shared.Attention)
		if pool, poolErr := s.poolPath(c.Namespace, c.Name); poolErr == nil {
			s.addOfflineNodes(ctx, u, pool, &v)
			s.addCrowding(ctx, u, c, pool, &v)
			s.addNodeClocks(ctx, u, pool, &v)
		}
		sil := readSilences(ctx, u.kube, c, s.now())
		sil.apply(c, &v)
		out[i] = summed(c, &v)
		out[i].Silenced = sil.cluster
	})

	// A cluster whose read the user did not wait for is left out, and shows again once read.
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

// summed is a cluster's health page cut down to what the fleet shows of it.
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

// shownClusters are the clusters the user may see, or nil with the request answered when they
// could not be read.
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
