package ui

import (
	"context"
	"fmt"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

type rebootReadyView struct {
	provisioner.RebootReadiness

	Answer provisioner.RebootAnswer `json:"answer"`
}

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
		readiness.Unanswering(reach.Unreachable)
	}
	for _, l := range s.allLocations(ctx) {
		other, err := s.rebootReadinessOf(ctx, kube, l.ID)
		if err != nil {
			return provisioner.RebootReadiness{}, err
		}
		readiness.Add(l.ID, &other)
	}
	return readiness, nil
}

// rebootReadinessOf is for a further Proxmox VE, which holds none of the management cluster.
func (s *Server) rebootReadinessOf(ctx context.Context, kube client.Client, location string) (provisioner.RebootReadiness, error) {
	record, found, err := provisioner.ReadEtcdHealthOf(ctx, kube, s.ClassNamespace, location)
	if err != nil {
		return provisioner.RebootReadiness{}, err //nolint:wrapcheck // names what it read
	}
	seen, _ := s.etcdSeenAt.LoadOrStore(location, &provisioner.EtcdHealthSeen{})
	age := seen.(*provisioner.EtcdHealthSeen).Age(record, s.now()) //nolint:forcetypeassert,errcheck // only these are stored
	return provisioner.ReadyForReboot(&record, found, nil, age), nil
}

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
