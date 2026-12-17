package ui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const fleetHealthItems = 3

type fleetHealthView struct {
	Namespace string          `json:"namespace"`
	Name      string          `json:"name"`
	Read      time.Time       `json:"read"`
	Verdict   string          `json:"verdict"`
	Workload  string          `json:"workload,omitempty"`
	Attention []attentionView `json:"attention"`
	More      int             `json:"more,omitempty"`
	Silenced  *silenceView    `json:"silenced,omitempty"`
	Problems  int             `json:"problems,omitempty"`
}

func (s *Server) fleetHealth(w http.ResponseWriter, r *http.Request, u user) {
	shown, ok := s.shownClusters(w, r, u)
	if !ok {
		return
	}
	ctx := r.Context()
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
	writeJSON(w, http.StatusOK, result)
}

func summed(c *clusterv1.Cluster, v *healthView) *fleetHealthView {
	items := slices.DeleteFunc(slices.Clone(v.Attention), func(a attentionView) bool { return a.Silenced != nil })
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
		Namespace: c.Namespace,
		Name:      c.Name,
		Read:      v.Read,
		Verdict:   v.Verdict,
		Workload:  v.Workload,
		Attention: slices.Clone(items),
		More:      more,
		Problems:  problems,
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
