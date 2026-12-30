package ui

import (
	"net/http"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type abandonRequest struct {
	Confirm string `json:"confirm"`
}

func abandonRefusal(c *clusterv1.Cluster) string {
	if c.DeletionTimestamp.IsZero() {
		return "the cluster is not being deleted"
	}
	return ""
}

func (s *Server) abandonDeletion(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privChange)
	if !ok {
		return
	}
	var req abandonRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.Confirm != c.Name {
		writeError(w, http.StatusUnprocessableEntity, "type the cluster's name to confirm")
		return
	}
	if refuse(w, abandonRefusal(c)) {
		return
	}
	if provisioner.Abandoned(c) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if err := annotate(r.Context(), u.kube, c, map[string]any{provisioner.AbandonAnnotation: c.Name}); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.Info("abandoned a cluster's deletion", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	w.WriteHeader(http.StatusAccepted)
}
