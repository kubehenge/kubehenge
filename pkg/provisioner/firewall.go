package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/luthermonson/go-proxmox"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const SecurityGroupsVariable = "securityGroups"

type SecurityGroups interface {
	SecurityGroups(ctx context.Context) ([]string, bool)
}

func (p *Proxmox) SecurityGroups(ctx context.Context) ([]string, bool) {
	var groups []struct {
		Group string `json:"group"`
	}
	if err := p.Client.Get(ctx, "/cluster/firewall/groups", &groups); err != nil {
		return nil, false
	}
	names := make([]string, 0, len(groups))
	for _, g := range groups {
		names = append(names, g.Group)
	}
	return names, true
}

type APIReach interface {
	APIReach(ctx context.Context) (*pve.APIReach, error)
}

type ManagementAddresses interface {
	Addresses(ctx context.Context) ([]string, error)
}

func (p *Proxmox) APIReach(ctx context.Context) (*pve.APIReach, error) {
	r, err := pve.ReadAPIReach(ctx, p.Client.Get)
	if err != nil {
		return nil, fmt.Errorf("reading the Proxmox VE firewall: %w", err)
	}
	return r, nil
}

func refused(err error) bool {
	return errors.Is(err, proxmox.ErrNotAuthorized) || errors.Is(err, pve.ErrForbidden)
}

// The datacenter firewall lets the API in only from the node's local network and the IPSet management.
func checkAPIReach(reach *pve.APIReach, management []string, endpoints []netip.Addr) field.ErrorList {
	var addrs []netip.Addr
	for _, text := range management {
		ip, err := netip.ParseAddr(text)
		if err == nil && slices.ContainsFunc(endpoints, func(e netip.Addr) bool { return e.Is4() == ip.Unmap().Is4() }) {
			addrs = append(addrs, ip.Unmap())
		}
	}
	cut := reach.Cut(addrs).Cut
	if len(cut) == 0 {
		return nil
	}
	path := field.NewPath("spec", "topology", "variables").Key(SecurityGroupsVariable)
	return field.ErrorList{field.Invalid(path, SecurityGroupsVariable, pve.LockoutMessage(cut))}
}

// Proxmox VE's firewall skips a VM rule naming a missing group.
func checkSecurityGroups(groups, existing []string) field.ErrorList {
	path := field.NewPath("spec", "topology", "variables").Key(SecurityGroupsVariable)
	var errs field.ErrorList
	for i, group := range groups {
		if !slices.Contains(existing, group) {
			errs = append(errs, field.Invalid(path.Index(i), group,
				fmt.Sprintf("Proxmox VE has no security group %s. Create it under Datacenter, Firewall, Security Group", group)))
		}
	}
	return errs
}

func (v *ClusterValidator) validateFirewall(ctx context.Context, old, c *clusterv1.Cluster) (field.ErrorList, admission.Warnings) {
	groupsChanged := old == nil || variableChanged(old, c, SecurityGroupsVariable)
	if !groupsChanged && !variableChanged(old, c, FirewallVariable) {
		return nil, nil
	}
	groups, _, _ := optionalVariable[[]string](c, SecurityGroupsVariable)
	if len(groups) == 0 {
		return nil, nil
	}
	if fw, set, _ := optionalVariable[Firewall](c, FirewallVariable); set && !fw.Enabled {
		path := field.NewPath("spec", "topology", "variables").Key(SecurityGroupsVariable)
		return field.ErrorList{field.Forbidden(path, "Security groups need the firewall on")}, nil
	}
	var errs field.ErrorList
	if v.Hooks.SecurityGroups != nil {
		if existing, readable := v.Hooks.SecurityGroups.SecurityGroups(ctx); readable {
			errs = checkSecurityGroups(groups, existing)
		}
	}
	if !groupsChanged {
		return errs, nil
	}
	reach, warnings := v.validateAPIReach(ctx)
	return append(errs, reach...), warnings
}

func (v *ClusterValidator) validateAPIReach(ctx context.Context) (field.ErrorList, admission.Warnings) {
	if v.Hooks.APIReach == nil || v.Hooks.Management == nil {
		return nil, nil
	}
	endpoints, port := pve.EndpointAddresses(ctx, v.Hooks.Endpoint)
	if len(endpoints) == 0 {
		return nil, nil
	}
	management, err := v.Hooks.Management.Addresses(ctx)
	if err != nil || len(management) == 0 {
		return nil, nil
	}
	reach, err := v.Hooks.APIReach.APIReach(ctx)
	if err != nil {
		return nil, nil
	}
	if !reach.Judges(endpoints, port) {
		return nil, admission.Warnings{pve.UnjudgedMessage}
	}
	return checkAPIReach(reach, management, endpoints), nil
}
