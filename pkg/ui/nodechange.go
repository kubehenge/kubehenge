package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// migratePrivilege is what Proxmox VE asks of whoever migrates a VM, on the management pool.
const migratePrivilege = "VM.Migrate"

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
	nodes := appliance.VMNodes(sight.vms, saved.NodeCount())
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

// offlineHost refuses the replacement of a member whose node is still listed but does not answer, or
// is missing from what the session sees: such a node may return, or cannot be proven gone.
func (s *Server) offlineHost(ctx context.Context, u user, sight memberSight, settings *appliance.Settings) error {
	if len(settings.Nodes) == 0 {
		return nil
	}
	nodes := appliance.VMNodes(sight.vms, len(sight.vms)+settings.NodeCount())
	var listed []pve.Node
	for i, node := range nodes {
		if node == "" || node == settings.Nodes[i%len(settings.Nodes)] {
			continue
		}
		if listed == nil {
			var err error
			if listed, err = s.Accounts.Nodes(ctx, u.ticket); err != nil {
				return fmt.Errorf("reading the nodes: %w", err)
			}
		}
		at := slices.IndexFunc(listed, func(n pve.Node) bool { return n.Node == node })
		switch {
		case at < 0 && sight.unreadable:
			return settingsError{fmt.Errorf("node %s is not in the Proxmox VE cluster. Replacing it needs Sys.Audit on /", node)}
		case at >= 0 && !listed[at].Online && slices.Contains(sight.members, node):
			return settingsError{fmt.Errorf("node %s is offline. Start it, or remove it from the Proxmox VE cluster to replace its management node", node)}
		}
	}
	return nil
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
	kube := s.currentKube()
	if kube == nil {
		return nil
	}
	set, err := provisioner.ManagementEtcd(ctx, kube, s.managementHosts())
	if err != nil {
		return fmt.Errorf("reading the management cluster's etcd: %w", err)
	}
	f.Errors = append(f.Errors, settings.NodeChangeEtcd(was, placed, set)...)
	return nil
}
