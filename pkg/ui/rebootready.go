package ui

import (
	"context"
	"fmt"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// rebootReadyView says whether Proxmox VE hosts may be rebooted, as `kubehenge appliance
// ready-for-reboot` does. Answer is for the node the request names, or for all of them.
type rebootReadyView struct {
	provisioner.RebootReadiness

	Answer provisioner.RebootAnswer `json:"answer"`
}

// rebootReady answers whether every etcd member of the management cluster and the workload clusters
// is healthy and, with ?node=, whether that Proxmox VE node's guests can go away without costing an
// etcd its quorum. The CLI and the Administration page both read this one answer.
func (s *Server) rebootReady(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	kube := s.currentKube()
	if kube == nil {
		writeError(w, http.StatusServiceUnavailable, "the management cluster is not set up yet")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), managementHealthTimeout)
	defer cancel()
	readiness, err := s.rebootReadiness(ctx, kube, u.ticket)
	if err != nil {
		s.Log.Warn("reading whether Proxmox VE hosts may reboot", "error", err)
		writeError(w, http.StatusBadGateway, "the management cluster does not answer: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rebootReadyView{RebootReadiness: readiness, Answer: readiness.For(r.URL.Query().Get("node"))})
}

// rebootReadiness joins the management cluster's etcd members, read now, with the record the
// controller keeps of the workload clusters'.
func (s *Server) rebootReadiness(ctx context.Context, kube client.Client, ticket *pve.Ticket) (provisioner.RebootReadiness, error) {
	record, found, err := provisioner.ReadEtcdHealth(ctx, kube, s.ClassNamespace)
	if err != nil {
		return provisioner.RebootReadiness{}, err //nolint:wrapcheck // names what it read
	}
	placed, placeErr := s.managementPlaces(ctx, ticket)
	management, err := provisioner.ManagementEtcd(ctx, kube, placed)
	if err != nil {
		return provisioner.RebootReadiness{}, err //nolint:wrapcheck // names what it read
	}
	readiness := provisioner.ReadyForReboot(&record, found, &management, s.etcdSeen.Age(record, s.now()))
	if placeErr != nil {
		readiness.Refuse("Proxmox VE would not say where the management VMs run, so the user may not see them: " + placeErr.Error())
	}
	if reach := s.proxmoxReach(ctx, kube); reach != nil {
		silent := make([]string, len(reach.Unreachable))
		for i, n := range reach.Unreachable {
			silent[i] = n.Node
		}
		readiness.Unanswering(silent)
	}
	return readiness, nil
}

// managementEtcd reads the management cluster's etcd members now. found is false
// where there is no cluster to read.
func (s *Server) managementEtcd(ctx context.Context) (provisioner.EtcdSet, bool, error) {
	kube := s.currentKube()
	if kube == nil {
		return provisioner.EtcdSet{}, false, nil
	}
	set, err := provisioner.ManagementEtcd(ctx, kube, nil)
	if err != nil {
		return set, false, fmt.Errorf("reading the management cluster's etcd: %w", err)
	}
	return set, true, nil
}

// managementPlaces is the Proxmox VE node each VM of the management pool runs on, by VM name, as
// the signed-in user sees them. The controller's token cannot see that pool. A name two VMs share
// is left out, since either could be the node's.
func (s *Server) managementPlaces(ctx context.Context, ticket *pve.Ticket) (map[string]string, error) {
	members, err := s.Accounts.PoolMembers(ctx, ticket, managementPool)
	if err != nil {
		return nil, err //nolint:wrapcheck // names what it read
	}
	placed := map[string]string{}
	seen := map[string]bool{}
	for i := range members {
		m := &members[i]
		if m.Template != 0 || m.Name == "" {
			continue
		}
		if seen[m.Name] {
			delete(placed, m.Name)
			continue
		}
		seen[m.Name] = true
		placed[m.Name] = m.Node
	}
	return placed, nil
}
