package tfprovider

import (
	"context"
	"fmt"
	"maps"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func (m *model) fill(ctx context.Context, have *cluster) error {
	m.ID = types.StringValue(have.Namespace + "/" + have.Name)
	m.Distribution = types.StringValue(have.Distribution)
	if m.Version.IsNull() || newer(m.Version.ValueString(), have.Version) {
		m.Version = types.StringValue(have.Version)
	}
	m.ControlPlaneReplicas = types.Int64Value(int64(have.ControlPlane.Desired))
	m.Endpoint = types.StringValue(have.Endpoint)
	prior, diags := poolsOf(ctx, m.Pools)
	if diags.HasError() {
		return fmt.Errorf("reading the pools: %s", diags.Errors()[0].Detail())
	}
	pools := map[string]poolModel{}
	for _, s := range have.WorkerPools {
		var was *poolModel
		if p, known := prior[s.Name]; known {
			was = &p
		}
		pools[s.Name] = poolFrom(was, &s)
	}
	m.Pools, diags = types.MapValueFrom(ctx, m.Pools.ElementType(ctx), pools)
	if diags.HasError() {
		return fmt.Errorf("reading the pools: %s", diags.Errors()[0].Detail())
	}
	var err error
	m.Variables, err = watched(m.Variables, have.Variables)
	return err
}

func poolFrom(was *poolModel, s *serverPool) poolModel {
	var p, before poolModel
	if was != nil {
		p, before = *was, *was
	}
	p.Autoscaling, p.Replicas = s.Autoscaling, types.Int64Null()
	if s.Autoscaling == nil {
		p.Replicas = types.Int64Value(int64(s.Replicas))
	}
	numbers := machineNumbers(&p)
	for key, v := range numbers {
		if was != nil && v.IsNull() {
			continue
		}
		*v = types.Int64Null()
		if n, ok := s.Machine[key].(float64); ok {
			*v = types.Int64Value(int64(n))
		}
	}
	if was == nil || before.Labels != nil {
		p.Labels = labelsFrom(before.Labels, s.Nodes.Labels)
	}
	if was == nil || before.Taints != nil {
		p.Taints = taintsFrom(before.Taints, s.Nodes.Taints)
	}
	if was == nil || before.Timeouts != nil {
		p.Timeouts = timeoutsFrom(before.Timeouts, s)
	}
	return p
}

func labelsFrom(was map[string]string, have []nodeLabel) map[string]string {
	if len(have) == 0 {
		if was == nil {
			return nil
		}
		return map[string]string{}
	}
	out := map[string]string{}
	for _, l := range have {
		out[l.Key] = l.Value
	}
	return maps.Clone(out)
}

func taintsFrom(was []taintModel, have []nodeTaint) []taintModel {
	if len(have) == 0 {
		if was == nil {
			return nil
		}
		return []taintModel{}
	}
	out := make([]taintModel, 0, len(have))
	for i, t := range have {
		value := types.StringValue(t.Value)
		if t.Value == "" && (i >= len(was) || was[i].Value.IsNull()) {
			value = types.StringNull()
		}
		out = append(out, taintModel{Key: t.Key, Value: value, Effect: t.Effect})
	}
	return out
}

func timeoutsFrom(was *nodeTimeoutModel, s *serverPool) *nodeTimeoutModel {
	t := s.Timeouts
	if was == nil && t.Drain == nil && t.VolumeDetach == nil && t.Deletion == nil {
		return nil
	}
	out := &nodeTimeoutModel{Drain: numberOf(t.Drain), VolumeDetach: numberOf(t.VolumeDetach), Deletion: numberOf(t.Deletion)}
	if was != nil {
		if was.Drain.IsNull() {
			out.Drain = was.Drain
		}
		if was.VolumeDetach.IsNull() {
			out.VolumeDetach = was.VolumeDetach
		}
		if was.Deletion.IsNull() {
			out.Deletion = was.Deletion
		}
	}
	return out
}
