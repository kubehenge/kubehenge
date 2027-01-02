package ui

import (
	"net/http"
	"slices"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func (s *Server) machinesFit(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, c *clusterv1.Cluster) bool {
	fit, err := provisioner.FitOf(c, class)
	if err != nil {
		return true
	}
	nodes, err := s.visibleNodes(r, u)
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	usable := slices.DeleteFunc(nodes, func(n pve.Node) bool {
		return !n.Online || len(fit.Nodes) > 0 && !slices.Contains(fit.Nodes, n.Node)
	})
	totals := make([]int64, len(usable))
	for i := range usable {
		totals[i] = usable[i].MaxMemory
	}
	if msg := fit.MemoryRefusal(totals); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return false
	}
	if fit.Storage == "" {
		return true
	}
	p := s.at(r.Context(), u)
	storages, err := p.accounts.Storages(r.Context(), p.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	var sites *provisioner.Sites
	if s.Sites != nil && p.location == nil {
		sites, _ = s.Sites(r.Context(), u.ticket)
	}
	var names []string
	for i := range usable {
		if sites == nil || sites.CanClone(c, usable[i].Node) {
			names = append(names, usable[i].Node)
		}
	}
	if msg := fit.DiskRefusal(storages, names); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return false
	}
	return true
}
