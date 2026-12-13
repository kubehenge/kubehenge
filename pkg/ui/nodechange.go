package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// migratePrivilege is what Proxmox VE asks of whoever migrates a VM, on the management pool.
const migratePrivilege = appliance.MigratePrivilege

// managementMember is one management node as Proxmox VE has its VM, for the setup page's node field.
type managementMember struct {
	Name string `json:"name"`
	// Node is where the VM is, empty where the member has none.
	Node string `json:"node,omitempty"`
	// Removed tells that the Proxmox VE cluster no longer lists Node. It is left out where the
	// session may not read the cluster's members.
	Removed *bool `json:"removed,omitempty"`
}

// memberSight is what Proxmox VE says now of where the management VMs are.
type memberSight struct {
	vms     []pve.Member
	members []string
	// unreadable tells that the session may not read the cluster's members, which a removed node
	// cannot then be told from one that is only absent from the node list.
	unreadable bool
}

// readMembers reads the management pool's VMs and the Proxmox VE cluster's nodes.
func (s *Server) readMembers(ctx context.Context, u user) (memberSight, error) {
	vms, err := s.Accounts.PoolMembers(ctx, u.ticket, managementPool)
	if err != nil {
		return memberSight{}, fmt.Errorf("reading the management VMs: %w", err)
	}
	members, err := s.Accounts.ClusterMembers(ctx, u.ticket)
	if err != nil && !errors.Is(err, pve.ErrForbidden) {
		return memberSight{}, fmt.Errorf("reading the Proxmox VE cluster's nodes: %w", err)
	}
	return memberSight{vms: vms, members: members, unreadable: err != nil}, nil
}

// memberViews lists the running management cluster's members for the setup page.
func (s *Server) memberViews(ctx context.Context, u user, saved *appliance.Settings) ([]managementMember, error) {
	sight, err := s.readMembers(ctx, u)
	if err != nil {
		return nil, err
	}
	nodes := appliance.VMNodes(sight.vms, sight.members, saved.NodeCount())
	out := make([]managementMember, len(nodes))
	for i, node := range nodes {
		out[i] = managementMember{Name: appliance.MemberName(i), Node: node}
		if node != "" && !sight.unreadable && len(sight.members) > 0 {
			gone := !slices.Contains(sight.members, node)
			out[i].Removed = &gone
		}
	}
	return out, nil
}

// placement reads where the running management cluster's members are now: nil without one. A
// member whose VM sits on a node that is no longer a member, or has no VM, has no place.
func (s *Server) placement(ctx context.Context, u user) ([]string, memberSight, error) {
	a := s.Appliance
	was := a.SavedSettings()
	if was == nil || !a.Ready() {
		return nil, memberSight{}, nil
	}
	sight, err := s.readMembers(ctx, u)
	if err != nil {
		return nil, sight, err
	}
	return appliance.Placement(sight.vms, sight.members, was.NodeCount()), sight, nil
}

// offlineHost refuses the replacement of a member whose node is still listed but does not answer.
func (s *Server) offlineHost(ctx context.Context, u user, sight memberSight, settings *appliance.Settings) error {
	err := appliance.OfflineHost(ctx, s.Accounts, u.ticket, settings, sight.vms, sight.members, sight.unreadable)
	if _, refused := errors.AsType[appliance.NodeRefusalError](err); refused {
		return settingsError{err}
	}
	return err //nolint:wrapcheck // OfflineHost wraps its reads and a refusal is shown as it is
}

// nodeChange adds what the change of the management nodes means to the findings: its warnings, and
// the errors etcd gives, read now.
func (s *Server) nodeChange(ctx context.Context, settings *appliance.Settings, placed []string, f *appliance.Findings) error {
	was := s.Appliance.SavedSettings()
	notes := settings.NodeChangeNotes(was, placed)
	if len(notes) == 0 {
		return nil
	}
	f.Warnings = append(f.Warnings, notes...)
	set, found, err := s.managementEtcd(ctx)
	if err != nil {
		return err
	}
	if !found {
		f.Errors = append(f.Errors, appliance.EtcdUnread)
		return nil
	}
	f.Errors = append(f.Errors, settings.NodeChangeEtcd(was, placed, set)...)
	return nil
}
