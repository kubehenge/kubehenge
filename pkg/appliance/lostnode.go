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

func (a *Appliance) Remaking() []string {
	names, err := os.ReadFile(a.remakingPath())
	if err != nil {
		return nil
	}
	return strings.Fields(string(names))
}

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

func (a *Appliance) applyCluster(ctx context.Context, j *Job, env []string, s *Settings, ids VMIDRange, ticket *pve.Ticket, change *foundNodes, check moveCheck) error {
	lost, err := a.lostNodes(ctx, change)
	if err != nil {
		return err
	}
	if len(lost) > 0 {
		if err = a.remake(ctx, j, env, s, ids, ticket, lost, check); err != nil {
			return err
		}
	}
	j.Add("Applying the management cluster")
	return a.applyWatched(ctx, j, env, s, ticket, check)
}

func (a *Appliance) remake(ctx context.Context, j *Job, env []string, s *Settings, ids VMIDRange, ticket *pve.Ticket, lost []string, check moveCheck) error {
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
	if err = a.applyWatched(ctx, j, env, s, ticket, check); err != nil {
		return fmt.Errorf("%s did not come back, and the Talos and Kubernetes versions are as before: %w", names, err)
	}
	if err = a.ForgetRemaking(); err != nil {
		return err
	}
	s.held = nil
	return a.writeConfig(s, ids)
}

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
