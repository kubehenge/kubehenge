package ui

import (
	"net/http"
	"slices"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// machinesFit refuses a cluster that could never run on the nodes and storage the user sees: a
// machine larger than the memory of every online node it may use, or the disks it starts with
// beyond the free space of a storage that reserves their whole size. Memory merely in use now is
// left to the controller, whose NodesLackMemory condition has the cluster wait for room. So is an
// autoscaled pool's maximum, which the autoscaler may never reach. Where a figure is not known,
// nothing is refused. It answers the request and returns false when it refuses.
func (s *Server) machinesFit(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, c *clusterv1.Cluster) bool {
	fit, err := provisioner.FitOf(c, class)
	if err != nil {
		// Admission says what is wrong with the sizes.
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
	storages, err := s.Accounts.Storages(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	var sites *provisioner.Sites
	if s.Sites != nil {
		// Where the templates' disks cannot be read, no node is left out.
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
