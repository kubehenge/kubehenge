package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

type settingsError struct{ error }

func (s *Server) setupPreflight(ctx context.Context, u user, settings *appliance.Settings) (appliance.Findings, []string, error) {
	a := s.Appliance
	placed, sight, err := s.placement(ctx, u)
	if err != nil {
		return appliance.Findings{}, nil, err
	}
	if err = s.offlineHost(ctx, u, sight, settings); err != nil {
		return appliance.Findings{}, nil, err
	}
	if err = a.Check(settings, placed); err != nil {
		return appliance.Findings{}, nil, settingsError{err}
	}
	owned := a.HasState()
	inv, err := s.inventory(ctx, u, settings, owned)
	if err != nil {
		return appliance.Findings{}, nil, err
	}
	inv.Placed = placed
	findings := settings.Preflight(inv, owned) //nolint:contextcheck // Preflight takes no context, and each DNS lookup in it has a deadline of its own
	err = s.nodeChange(ctx, settings, placed, &findings)
	return findings, placed, err
}

func (s *Server) inventory(ctx context.Context, u user, settings *appliance.Settings, owned bool) (*appliance.Inventory, error) { //nolint:revive // owned picks which reads apply, not a mode of one
	inv := &appliance.Inventory{ProxmoxURL: s.Appliance.ProxmoxURL, DNSPort: s.DNSPort}
	if saved := s.Appliance.SavedSettings(); saved != nil {
		inv.SavedWorkload = saved.WorkloadDatastores
	}
	var err error
	if inv.Storages, err = s.Accounts.Storages(ctx, u.ticket); err != nil {
		return nil, fmt.Errorf("reading the storages: %w", err)
	}
	if inv.Nodes, err = s.Accounts.Nodes(ctx, u.ticket); err != nil {
		return nil, fmt.Errorf("reading the nodes: %w", err)
	}
	inv.NodeVersions = s.Accounts.NodeVersions(ctx, u.ticket, inv.Nodes)
	names, err := s.Accounts.AccessNames(ctx, u.ticket)
	if err != nil {
		return nil, fmt.Errorf("reading the pools, roles, users and groups: %w", err)
	}
	inv.Pools, inv.Roles, inv.Users, inv.Groups = names.Pools, names.Roles, names.Users, names.Groups
	if err = s.readBridges(ctx, u, inv); err != nil {
		return nil, err
	}
	if inv.Networks, err = s.readNetworks(ctx, u, settings); err != nil {
		return nil, err
	}
	if reported, err := s.Accounts.NodeAddresses(ctx, u.ticket); err == nil {
		for node, text := range reported {
			if ip, err := netip.ParseAddr(text); err == nil {
				inv.NodeAddresses[node] = append(inv.NodeAddresses[node], ip)
			}
		}
	}
	if reach, err := s.Accounts.APIReach(ctx, u.ticket); err == nil {
		inv.APIReach = reach
	}
	s.readHDDs(ctx, u, settings, inv)
	inv.Route = appliance.RouteToAPI(ctx, s.Appliance.ProxmoxURL)
	if !owned {
		inv.Answering = s.probe(ctx, setupAddresses(settings))
		if idErr := s.readVMIDs(ctx, u, inv); idErr != nil {
			return nil, idErr
		}
		runs, runsErr := s.managementRuns(ctx, u)
		if runsErr != nil {
			return nil, runsErr
		}
		inv.ManagementRuns = runs
	}
	return inv, nil
}

func (s *Server) readHDDs(ctx context.Context, u user, settings *appliance.Settings, inv *appliance.Inventory) {
	online := map[string]bool{}
	for _, n := range inv.Nodes {
		online[n.Node] = n.Online
	}
	for _, node := range settings.Nodes {
		if !online[node] {
			continue
		}
		for i := range inv.Storages {
			st := inv.Storages[i]
			if st.Storage != settings.VMDatastore || st.Node != node || !st.Active || !s.Accounts.OnHDD(ctx, u.ticket, node, st.Type, st.Backing) {
				continue
			}
			if inv.HDDOnly == nil {
				inv.HDDOnly = map[string]map[string]bool{}
			}
			if inv.HDDOnly[node] == nil {
				inv.HDDOnly[node] = map[string]bool{}
			}
			inv.HDDOnly[node][st.Storage] = true
		}
	}
}

func (s *Server) managementRuns(ctx context.Context, u user) (bool, error) {
	runs, err := s.Accounts.ManagementRuns(ctx, u.ticket)
	if err != nil && !errors.Is(err, pve.ErrForbidden) {
		return false, fmt.Errorf("reading the VMs: %w", err)
	}
	return runs, nil
}

func (s *Server) readVMIDs(ctx context.Context, u user, inv *appliance.Inventory) error {
	next, err := s.Accounts.NextID(ctx, u.ticket)
	if err != nil && !errors.Is(err, pve.ErrForbidden) {
		return fmt.Errorf("reading the VM ID range under Datacenter, Options: %w", err)
	}
	inv.NextID = next
	ids, err := s.Accounts.VMIDs(ctx, u.ticket)
	if err != nil {
		return fmt.Errorf("reading the VM IDs: %w", err)
	}
	inv.UsedVMIDs = make(map[int]bool, len(ids))
	for _, id := range ids {
		inv.UsedVMIDs[id] = true
	}
	return nil
}

func (s *Server) readBridges(ctx context.Context, u user, inv *appliance.Inventory) error {
	inv.Bridges = map[string][]pve.Bridge{}
	inv.NodeAddresses = map[string][]netip.Addr{}
	for _, n := range inv.Nodes {
		if !n.Online {
			continue
		}
		bridges, err := s.Accounts.Bridges(ctx, u.ticket, n.Node)
		if errors.Is(err, pve.ErrForbidden) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading the bridges of %s: %w", n.Node, err)
		}
		inv.Bridges[n.Node] = bridges
		for i := range bridges {
			if own, ok := ownAddress(bridges[i].CIDR, true); ok {
				inv.NodeAddresses[n.Node] = append(inv.NodeAddresses[n.Node], own.Addr())
			}
			if own, ok := ownAddress(bridges[i].CIDR6, false); ok {
				inv.NodeAddresses[n.Node] = append(inv.NodeAddresses[n.Node], own.Addr())
			}
		}
	}
	return nil
}

func (s *Server) readNetworks(ctx context.Context, u user, settings *appliance.Settings) (map[string]pve.Network, error) {
	networks := map[string]pve.Network{}
	for _, ref := range append([]string{settings.Bridge}, settings.WorkloadBridges...) {
		_, name := pve.SplitBridge(ref)
		if _, done := networks[name]; done || name == "" {
			continue
		}
		network, err := s.Accounts.Network(ctx, u.ticket, name)
		if errors.Is(err, pve.ErrForbidden) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading bridge %s: %w", name, err)
		}
		networks[name] = network
	}
	return networks, nil
}

func setupAddresses(settings *appliance.Settings) []netip.Addr {
	var out []netip.Addr
	for _, text := range slices.Concat([]string{settings.APIAddress}, settings.NodeAddresses, settings.NodeAddressesIPv6) {
		host, _, _ := strings.Cut(text, "/")
		if ip, err := netip.ParseAddr(host); err == nil && !ip.Is4In6() && ip.Zone() == "" {
			out = append(out, ip)
		}
	}
	return out
}

func (s *Server) setupCheck(w http.ResponseWriter, r *http.Request, u user) {
	if s.Appliance == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	var req struct {
		Settings appliance.Settings `json:"settings"`
	}
	if !readObjectJSON(w, r, &req) {
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	findings, _, err := s.setupPreflight(r.Context(), u, &req.Settings)
	if err != nil {
		s.writeSetupError(w, r, err)
		return
	}
	site := s.Appliance.CheckSite(r.Context(), &req.Settings)
	findings.Errors = append(findings.Errors, site.Errors...)
	findings.Warnings = append(findings.Warnings, site.Warnings...)
	findings.Warnings = append(findings.Warnings, req.Settings.EgressWarnings()...)
	findings.MissingRoots = site.MissingRoots
	writeJSON(w, http.StatusOK, findings)
}

func (s *Server) writeSetupError(w http.ResponseWriter, r *http.Request, err error) {
	if _, invalid := errors.AsType[settingsError](err); invalid {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.proxmoxError(w, r, err)
}
