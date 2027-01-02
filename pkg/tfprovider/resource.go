package tfprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/kubehenge/kubehenge/pkg/client"
)

const (
	heldReads  = 3
	controller = "the controller"
	marker     = "kubehenge"
)

var (
	_ resource.ResourceWithConfigure      = (*clusterResource)(nil)
	_ resource.ResourceWithImportState    = (*clusterResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*clusterResource)(nil)
	_ resource.ResourceWithValidateConfig = (*clusterResource)(nil)
)

type clusterResource struct{ api *client.Client }

func (*clusterResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster"
}

func (r *clusterResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if api, ok := req.ProviderData.(*client.Client); ok {
		r.api = api
	}
}

func (*clusterResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	namespace, name, ok := strings.Cut(req.ID, "/")
	if !ok || namespace == "" || name == "" {
		resp.Diagnostics.AddError("Import id", "Give the cluster as namespace/name.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("namespace"), namespace)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}

func clusterPath(m *model) string {
	return client.ClusterPath(m.Namespace.ValueString(), m.Name.ValueString())
}

func refusedWith(err error, status int) bool {
	refusal, ok := errors.AsType[*client.RefusalError](err)
	return ok && refusal.Status == status
}

func absent(err error) bool {
	refusal, ok := errors.AsType[*client.RefusalError](err)
	return ok && refusal.Status == http.StatusNotFound && refusal.Kubehenge
}

func (r *clusterResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) { //nolint:gocritic // the framework's signature
	var m model
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	have, err := r.get(ctx, &m)
	if absent(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err == nil {
		err = m.fill(ctx, have)
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading the cluster", err.Error())
		return
	}
	if !m.Ready.ValueBool() {
		pools, diags := poolsOf(ctx, m.Pools)
		resp.Diagnostics.Append(diags...)
		settled, err := have.Settled(workerRange(pools))
		m.Ready = types.BoolValue(m.Ready.IsNull() || err == nil && settled)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, marker, []byte("true"))...)
}

func (r *clusterResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) { //nolint:gocritic // the framework's signature
	var m model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := m.Timeouts.Create(ctx, createWait)
	resp.Diagnostics.Append(diags...)
	if err := r.post(ctx, &m, timeout); err != nil {
		resp.Diagnostics.AddError("Creating the cluster", err.Error())
		return
	}
	m.ID = types.StringValue(m.Namespace.ValueString() + "/" + m.Name.ValueString())
	m.Endpoint, m.Ready = types.StringValue(""), types.BoolValue(false)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, marker, []byte("true"))...)
	have, err := r.wait(ctx, &m, "the creation", timeout)
	if err != nil {
		resp.Diagnostics.AddError("Waiting for the cluster", err.Error())
		return
	}
	m.Endpoint, m.Ready = types.StringValue(have.Endpoint), types.BoolValue(true)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *clusterResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) { //nolint:gocritic // the framework's signature
	var want, was model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &want)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &was)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := want.Timeouts.Update(ctx, updateWait)
	resp.Diagnostics.Append(diags...)
	sent, err := r.send(ctx, &want, &was, timeout)
	if err != nil && sent == 0 {
		resp.Diagnostics.AddError("Changing the cluster", err.Error())
		return
	}
	want.Ready = types.BoolValue(false)
	resp.Diagnostics.Append(resp.State.Set(ctx, &want)...)
	if err == nil {
		_, err = r.wait(ctx, &want, "the change", timeout)
	}
	if err != nil {
		resp.Diagnostics.AddError("Changing the cluster", err.Error())
		return
	}
	want.Ready = types.BoolValue(true)
	resp.Diagnostics.Append(resp.State.Set(ctx, &want)...)
}

func (r *clusterResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) { //nolint:gocritic // the framework's signature
	var m model
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := m.Timeouts.Delete(ctx, deleteWait)
	resp.Diagnostics.Append(diags...)
	err := r.askDelete(ctx, &m, timeout)
	if err == nil {
		err = r.waitGone(ctx, &m, timeout)
	}
	if err != nil {
		resp.Diagnostics.AddError("Deleting the cluster", err.Error())
	}
}

func (r *clusterResource) get(ctx context.Context, m *model) (*cluster, error) {
	have := &cluster{}
	if err := r.api.Call(ctx, http.MethodGet, clusterPath(m), nil, have); err != nil {
		return nil, err //nolint:wrapcheck // the interface's own words
	}
	return have, nil
}

func (r *clusterResource) post(ctx context.Context, m *model, timeout time.Duration) error {
	manifest, err := manifestOf(ctx, m)
	if err != nil {
		return err
	}
	sent := false
	return client.Follow(ctx, timeout, "the creation request", "the interface", func(ctx context.Context) (bool, error) { //nolint:wrapcheck // worded where it arose
		if sent {
			if _, err := r.get(ctx, m); !absent(err) {
				return err == nil || !client.Passing(err), err
			}
		}
		sent = true
		err := r.api.Call(ctx, http.MethodPost, "/api/cluster-specs", map[string]string{"spec": manifest}, nil)
		return err == nil || !client.Passing(err), err //nolint:wrapcheck // worded where it arose
	})
}

func (r *clusterResource) wait(ctx context.Context, m *model, what string, timeout time.Duration) (*cluster, error) {
	pools, diags := poolsOf(ctx, m.Pools)
	if diags.HasError() {
		return nil, fmt.Errorf("reading the pools: %s", diags.Errors()[0].Detail())
	}
	fewest, most := workerRange(pools)
	var have *cluster
	held := 0
	err := client.Follow(ctx, timeout, what, controller, func(ctx context.Context) (bool, error) {
		var err error
		if have, err = r.get(ctx, m); err != nil {
			return !client.Passing(err), err
		}
		settled, err := have.Settled(fewest, most)
		if err != nil {
			return true, err //nolint:wrapcheck // why the cluster stopped
		}
		held++
		if !settled {
			held = 0
		}
		return held >= heldReads, nil
	})
	return have, err //nolint:wrapcheck // worded where it arose
}

// A new autoscaled pool takes two requests: the interface adds it, then switches autoscaling on.
const requests = 2

func (r *clusterResource) send(ctx context.Context, want, was *model, timeout time.Duration) (int, error) {
	sent := 0
	var busy error
	err := client.Follow(ctx, timeout, "the change", "the interface", func(ctx context.Context) (bool, error) {
		have, err := r.get(ctx, want)
		if err != nil {
			return !client.Passing(err), err
		}
		change, err := changesOf(ctx, want, was, have)
		if err != nil || change.empty() || sent == requests {
			return true, err
		}
		err = r.api.Call(ctx, http.MethodPatch, clusterPath(want), change, nil)
		switch {
		case err == nil:
			sent++
		case refusedWith(err, http.StatusConflict):
			busy = err
		default:
			return !client.Passing(err), err //nolint:wrapcheck // worded where it arose
		}
		return false, nil
	})
	if err != nil && busy != nil {
		err = fmt.Errorf("%w. Last answer: %w", err, busy)
	}
	return sent, err
}

func (r *clusterResource) askDelete(ctx context.Context, m *model, timeout time.Duration) error {
	return client.Follow(ctx, timeout, "the deletion request", "the interface", func(ctx context.Context) (bool, error) { //nolint:wrapcheck // worded where it arose
		have, err := r.get(ctx, m)
		switch {
		case absent(err), err == nil && have.Deleting:
			return true, nil
		case err != nil:
			return !client.Passing(err), err
		}
		err = r.api.Call(ctx, http.MethodDelete, clusterPath(m), map[string]string{"confirm": m.Name.ValueString()}, nil)
		switch {
		case err == nil, absent(err):
			return true, nil
		case refusedWith(err, http.StatusConflict):
			return false, nil
		}
		return !client.Passing(err), err //nolint:wrapcheck // worded where it arose
	})
}

func (r *clusterResource) waitGone(ctx context.Context, m *model, timeout time.Duration) error {
	var waiting []string
	err := client.Follow(ctx, timeout, "the deletion", controller, func(ctx context.Context) (bool, error) {
		var all []client.Cluster
		if err := r.api.Call(ctx, http.MethodGet, "/api/clusters", nil, &all); err != nil {
			return !client.Passing(err), err //nolint:wrapcheck // worded where it arose
		}
		for i := range all {
			if client.ClusterPath(all[i].Namespace, all[i].Name) != clusterPath(m) {
				continue
			}
			waiting = nil
			if d := all[i].Deletion; d != nil {
				for _, w := range d.Waiting {
					waiting = append(waiting, w.String())
				}
			}
			return false, nil
		}
		return true, nil
	})
	if err != nil && len(waiting) > 0 {
		return fmt.Errorf("%w. The deletion waits for %s", err, strings.Join(waiting, ", "))
	}
	return err //nolint:wrapcheck // worded where it arose
}
