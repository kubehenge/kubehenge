package tfprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"k8s.io/apimachinery/pkg/util/version"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type patch struct {
	Version              *string                      `json:"version,omitempty"`
	ControlPlaneReplicas *int32                       `json:"controlPlaneReplicas,omitempty"`
	Autoscaling          map[string]*autoscalingModel `json:"autoscaling,omitempty"`
	Pools                map[string]*poolPatch        `json:"pools,omitempty"`
	Variables            map[string]json.RawMessage   `json:"variables,omitempty"`
	Confirm              string                       `json:"confirm,omitempty"`
}

type poolPatch struct {
	Add      bool                      `json:"add,omitempty"`
	Replicas *int32                    `json:"replicas,omitempty"`
	Machine  json.RawMessage           `json:"machine,omitempty"`
	Timeouts *provisioner.NodeTimeouts `json:"timeouts,omitempty"`
	Nodes    json.RawMessage           `json:"nodes,omitempty"`
}

func (p *patch) empty() bool {
	return p.Version == nil && p.ControlPlaneReplicas == nil && len(p.Autoscaling)+len(p.Pools)+len(p.Variables) == 0
}

func newer(want, have string) bool {
	w, errW := version.ParseSemantic(want)
	h, errH := version.ParseSemantic(have)
	if errW != nil || errH != nil {
		return want != have
	}
	return h.LessThan(w) || (!w.LessThan(h) && want > have)
}

func changesOf(ctx context.Context, want, was *model, have *cluster) (*patch, error) {
	p := &patch{Autoscaling: map[string]*autoscalingModel{}, Pools: map[string]*poolPatch{}, Variables: map[string]json.RawMessage{}}
	if v := want.Version.ValueString(); newer(v, have.Version) {
		p.Version = &v
	}
	if n := int32Of(want.ControlPlaneReplicas); n != nil && *n != have.ControlPlane.Desired {
		p.ControlPlaneReplicas = n
	}
	if err := p.setPools(ctx, want, was, have.WorkerPools); err != nil {
		return nil, err
	}
	if err := p.setVariables(want, have.Variables); err != nil {
		return nil, err
	}
	if !p.empty() {
		p.Confirm = want.Name.ValueString()
	}
	return p, nil
}

func (p *patch) setPools(ctx context.Context, want, was *model, have []serverPool) error {
	wanted, diags := poolsOf(ctx, want.Pools)
	before, more := poolsOf(ctx, was.Pools)
	diags.Append(more...)
	if diags.HasError() {
		return fmt.Errorf("reading the pools: %s", diags.Errors()[0].Detail())
	}
	there := map[string]serverPool{}
	for _, s := range have {
		there[s.Name] = s
		if _, kept := wanted[s.Name]; !kept {
			p.Pools[s.Name] = nil
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		s, exists := there[name]
		if !exists {
			w := wanted[name]
			added, err := addedPool(&w)
			if err != nil {
				return err
			}
			p.Pools[name] = added
			continue
		}
		w, b := wanted[name], before[name]
		if err := p.setPool(&w, &b, &s); err != nil {
			return err
		}
	}
	return nil
}

func addedPool(w *poolModel) (*poolPatch, error) {
	change := &poolPatch{Add: true, Replicas: int32Of(w.Replicas)}
	if w.Autoscaling != nil {
		change.Replicas = &w.Autoscaling.Min
	}
	md, err := deploymentOf("", w)
	if err != nil {
		return nil, err
	}
	for _, o := range md.Variables.Overrides {
		if o.Name == "workerMachine" {
			change.Machine = o.Value.Raw
		} else {
			change.Nodes = o.Value.Raw
		}
	}
	if w.Timeouts != nil {
		t := timeoutsOf(w.Timeouts)
		change.Timeouts = &t
	}
	return change, nil
}

func (p *patch) setPool(want, was *poolModel, have *serverPool) error {
	if !same(want.Autoscaling, have.Autoscaling) {
		p.Autoscaling[have.Name] = want.Autoscaling
	}
	change := poolPatch{}
	if n := int32Of(want.Replicas); n != nil && (have.Autoscaling != nil || *n != have.Replicas) {
		change.Replicas = n
	}
	var err error
	if change.Machine, err = machinePatch(want, was, have.Machine); err != nil {
		return err
	}
	if change.Nodes, err = nodesPatch(want, was, have.Nodes); err != nil {
		return err
	}
	change.Timeouts = timeoutsPatch(want.Timeouts, was.Timeouts, have.Timeouts)
	if !same(change, poolPatch{}) {
		p.Pools[have.Name] = &change
	}
	return nil
}

func machinePatch(want, was *poolModel, have map[string]any) (json.RawMessage, error) {
	machine := maps.Clone(have)
	if machine == nil {
		machine = map[string]any{}
	}
	before := machineNumbers(was)
	for key, v := range machineNumbers(want) {
		if n := int32Of(*v); n != nil {
			machine[key] = *n
		} else if !before[key].IsNull() {
			delete(machine, key)
		}
	}
	switch {
	case same(machine, have), len(machine) == 0 && len(have) == 0:
		return nil, nil
	case len(machine) == 0:
		return json.RawMessage("null"), nil
	}
	return encoded(machine)
}

func nodesPatch(want, was *poolModel, have nodeSettings) (json.RawMessage, error) {
	nodes := have
	if want.Labels != nil || was.Labels != nil {
		nodes.Labels = labelList(want.Labels)
	}
	if want.Taints != nil || was.Taints != nil {
		nodes.Taints = taintList(want.Taints)
	}
	switch {
	case same(sorted(nodes), sorted(have)):
		return nil, nil
	case len(nodes.Labels)+len(nodes.Taints) == 0:
		return json.RawMessage("null"), nil
	}
	return encoded(nodes)
}

func timeoutsPatch(want, was *nodeTimeoutModel, have provisioner.NodeTimeouts) *provisioner.NodeTimeouts {
	wanted, before, out := timeoutsOf(want), timeoutsOf(was), have
	for _, f := range []struct{ want, was, out **int32 }{
		{&wanted.Drain, &before.Drain, &out.Drain},
		{&wanted.VolumeDetach, &before.VolumeDetach, &out.VolumeDetach},
		{&wanted.Deletion, &before.Deletion, &out.Deletion},
	} {
		if *f.want != nil || *f.was != nil {
			*f.out = *f.want
		}
	}
	if same(out, have) {
		return nil
	}
	return &out
}
