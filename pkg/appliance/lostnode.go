package appliance

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// LostNodes are the management nodes to make again before a version changes: unhealthy, with their
// VM gone or set out for by an earlier run, fewer than half of the members, and every other healthy.
// hosts are the Proxmox VE cluster's nodes, or none when they cannot be read.
func LostNodes(set provisioner.EtcdSet, vms []pve.Member, hosts, remaking []string) []string {
	if len(hosts) > 0 {
		vms = slices.DeleteFunc(slices.Clone(vms), func(v pve.Member) bool { return !slices.Contains(hosts, v.Node) })
	}
	gone := goneNodes(set, vms)
	var lost []string
	for _, m := range set.Members {
		if !m.Healthy && (slices.Contains(gone, m.Machine) || slices.Contains(remaking, m.Machine)) {
			lost = append(lost, m.Machine)
		}
	}
	if 2*len(lost) >= len(set.Members) || set.Healthy() != len(set.Members)-len(lost) {
		return nil
	}
	return lost
}

// goneNodes are the unhealthy management nodes whose VM Proxmox VE's listing lacks while it shows
// every healthy one's. An offline host's VM is soon listed without its name, so a listing with such
// a VM says nothing.
func goneNodes(set provisioner.EtcdSet, vms []pve.Member) []string {
	if slices.ContainsFunc(vms, func(v pve.Member) bool { return v.Name == "" }) {
		return nil
	}
	var gone []string
	for _, m := range set.Members {
		switch {
		case slices.ContainsFunc(vms, func(v pve.Member) bool { return v.Name == m.Machine }):
		case m.Healthy:
			return nil
		default:
			gone = append(gone, m.Machine)
		}
	}
	return gone
}

func (a *Appliance) remakingPath() string { return filepath.Join(a.workdir(), "remaking") }

// Remaking are the nodes a run set out to make again and did not see come back.
func (a *Appliance) Remaking() []string {
	names, err := os.ReadFile(a.remakingPath())
	if err != nil {
		return nil
	}
	return strings.Fields(string(names))
}

// ForgetRemaking drops those names, once every node is healthy.
func (a *Appliance) ForgetRemaking() error { return removeFile(a.remakingPath()) }

func (a *Appliance) lostNodes(ctx context.Context, change *foundNodes) ([]string, error) {
	if a.ManagementEtcd == nil {
		return nil, nil
	}
	set, found, err := a.ManagementEtcd(ctx)
	if err != nil || !found || len(set.Members) == 0 {
		return nil, nil //nolint:nilerr // an apply also repairs a cluster that does not answer
	}
	if set.Healthy() == len(set.Members) {
		return nil, a.ForgetRemaking()
	}
	return LostNodes(set, change.vms, change.members, a.Remaking()), nil
}

// applyCluster applies the module, after making lost nodes again.
func (a *Appliance) applyCluster(ctx context.Context, j *Job, env []string, s *Settings, ids VMIDRange, ticket *pve.Ticket, change *foundNodes) error {
	lost, err := a.lostNodes(ctx, change)
	if err != nil {
		return err
	}
	if len(lost) > 0 {
		if err = a.remake(ctx, j, env, s, ids, ticket, lost); err != nil {
			return err
		}
	}
	j.Add("Applying the management cluster")
	return a.applyWatched(ctx, j, env, s, ticket)
}

// remake makes the lost nodes' VMs again on the versions applied today, so that no other node reboots
// for a version while one is missing. The apply ends once Talos reads every node as healthy.
func (a *Appliance) remake(ctx context.Context, j *Job, env []string, s *Settings, ids VMIDRange, ticket *pve.Ticket, lost []string) error {
	pulled, err := a.read(ctx, env, "state", "pull")
	if err != nil {
		return err
	}
	if s.held, err = heldVersions(pulled); err != nil {
		return err
	}
	defer func() { s.held = nil }()
	if err = WriteFileAtomic(a.remakingPath(), []byte(strings.Join(lost, "\n"))); err != nil {
		return err
	}
	if err = a.writeConfig(s, ids); err != nil {
		return err
	}
	names := strings.Join(lost, ", ")
	j.Add("Making " + names + " again before anything else changes")
	if err = a.applyWatched(ctx, j, env, s, ticket); err != nil {
		return fmt.Errorf("%s did not come back, and the Talos and Kubernetes versions are as before: %w", names, err)
	}
	if err = a.ForgetRemaking(); err != nil {
		return err
	}
	s.held = nil
	return a.writeConfig(s, ids)
}

// heldVersions are the versions the state's nodes run, by the keys of the module's
// version_overrides. Nodes on different Talos versions hold none, as holding one would lower a node.
func heldVersions(pulled []byte) (map[string]string, error) {
	var state struct {
		Resources []stateResource `json:"resources"`
	}
	if err := json.Unmarshal(pulled, &state); err != nil {
		return nil, fmt.Errorf("reading the state: %w", err)
	}
	held, talos := map[string]string{}, map[string]bool{}
	for i := range state.Resources {
		r := &state.Resources[i]
		for _, in := range r.Instances {
			switch r.Type {
			case "talos_machine":
				talos[in.Attributes.Image[strings.LastIndex(in.Attributes.Image, ":")+1:]] = true
			case "talos_cluster":
				held["kubernetes"] = in.Attributes.KubernetesVersion
			}
		}
	}
	if len(talos) == 1 {
		for version := range talos {
			held["talos"] = version
		}
	}
	return held, nil
}
