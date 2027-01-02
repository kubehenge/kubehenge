package tfprovider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const unchecked = "The plan was not checked by Kubehenge"

const existsHelp = `Nothing is changed or deleted. ADDRESS below is the resource named with this error, and terraform takes the same commands.

If an earlier apply timed out or was stopped while creating the cluster, keep it, and apply again to wait for it:
  tofu untaint ADDRESS

If the cluster is not in your state, take it over:
  tofu import ADDRESS %s/%s

To replace it, delete it first, then apply again:
  tofu destroy -refresh=false -target=ADDRESS`

func (*clusterResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m model
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, err := variablesOf(m.Variables); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("variables"), "Settings", err.Error())
	}
	if !req.Config.Raw.IsFullyKnown() {
		return
	}
	pools, diags := poolsOf(ctx, m.Pools)
	resp.Diagnostics.Append(diags...)
	for name, p := range pools {
		if p.Replicas.IsNull() == (p.Autoscaling == nil) {
			resp.Diagnostics.AddAttributeError(path.Root("pools").AtMapKey(name), "Pool "+name, "Set replicas or autoscaling, not both.")
		}
	}
}

func (r *clusterResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) { //nolint:gocritic // the framework's signature
	if req.Plan.Raw.IsNull() || r.api == nil {
		return
	}
	var want model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &want)...)
	if resp.Diagnostics.HasError() || want.Name.IsUnknown() || want.Namespace.IsUnknown() {
		return
	}
	known := req.Config.Raw.IsFullyKnown()
	if req.State.Raw.IsNull() {
		replacing, diags := req.Private.GetKey(ctx, marker)
		resp.Diagnostics.Append(diags...)
		if replacing == nil {
			r.planCreate(ctx, &want, known, resp)
		}
		return
	}
	var was model
	resp.Diagnostics.Append(req.State.Get(ctx, &was)...)
	if resp.Diagnostics.HasError() || !keptFixed(&want, &was, resp) {
		return
	}
	changed := !want.Version.Equal(was.Version) || !want.ControlPlaneReplicas.Equal(was.ControlPlaneReplicas) ||
		!want.Pools.Equal(was.Pools) || !want.Variables.Equal(was.Variables)
	ready := types.BoolValue(true)
	if changed || !was.Ready.ValueBool() {
		ready = types.BoolUnknown()
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ready"), ready)...)
	warnDropped(&want, &was, resp)
	if changed && known {
		r.planChange(ctx, &want, &was, resp)
	}
}

func keptFixed(want, was *model, resp *resource.ModifyPlanResponse) bool {
	for _, f := range []struct {
		name      string
		want, was types.String
	}{{"name", want.Name, was.Name}, {"namespace", want.Namespace, was.Namespace}, {"distribution", want.Distribution, was.Distribution}} {
		if f.want.IsUnknown() || f.want.Equal(f.was) {
			continue
		}
		resp.Diagnostics.AddAttributeError(path.Root(f.name), f.name+" cannot change", fmt.Sprintf(
			"%s of the cluster %s is %q. Set it back, or delete the cluster first, then apply again:\n  tofu destroy -refresh=false -target=ADDRESS\n"+
				"ADDRESS is the resource named with this error, and terraform takes the same command.", f.name, was.ID.ValueString(), f.was.ValueString()))
	}
	return !resp.Diagnostics.HasError()
}

func warnDropped(want, was *model, resp *resource.ModifyPlanResponse) {
	if want.Variables.IsUnknown() {
		return
	}
	before, errBefore := variablesOf(was.Variables)
	after, errAfter := variablesOf(want.Variables)
	if gone := dropped(before, after, ""); errBefore == nil && errAfter == nil && len(gone) > 0 {
		resp.Diagnostics.AddAttributeWarning(path.Root("variables"), "Removed settings keep their values",
			"No longer watched: "+strings.Join(gone, ", ")+".")
	}
}

func (r *clusterResource) planCreate(ctx context.Context, want *model, known bool, resp *resource.ModifyPlanResponse) {
	_, err := r.get(ctx, want)
	switch {
	case err == nil:
		namespace, name := want.Namespace.ValueString(), want.Name.ValueString()
		resp.Diagnostics.AddError("The cluster "+namespace+"/"+name+" already exists", fmt.Sprintf(existsHelp, namespace, name))
		return
	case !absent(err):
		resp.Diagnostics.AddError("Looking for the cluster", err.Error())
		return
	case !known:
		return
	}
	manifest, err := manifestOf(ctx, want)
	if err != nil {
		resp.Diagnostics.AddError("The cluster", err.Error())
		return
	}
	var answer struct {
		Warnings []string `json:"warnings"`
	}
	err = r.api.Call(ctx, http.MethodPost, "/api/cluster-specs?dryRun=All", map[string]string{"spec": manifest}, &answer)
	switch {
	case refusedWith(err, http.StatusForbidden):
		resp.Diagnostics.AddWarning(unchecked, err.Error())
	case err != nil:
		resp.Diagnostics.AddError("Kubehenge refuses the cluster", err.Error())
	}
	for _, w := range answer.Warnings {
		resp.Diagnostics.AddWarning("Kubehenge", w)
	}
}

type plannedChange struct {
	Setting string `json:"setting"`
	Effect  string `json:"effect"`
}

func (r *clusterResource) planChange(ctx context.Context, want, was *model, resp *resource.ModifyPlanResponse) {
	have, err := r.get(ctx, was)
	if err != nil {
		resp.Diagnostics.AddError("Reading the cluster", err.Error())
		return
	}
	change, err := changesOf(ctx, want, was, have)
	if err != nil {
		resp.Diagnostics.AddError("The change", err.Error())
		return
	}
	if change.empty() {
		return
	}
	var answer struct {
		Changes  []plannedChange `json:"changes"`
		Warnings []string        `json:"warnings"`
	}
	err = r.api.Call(ctx, http.MethodPost, clusterPath(was)+"/plan", change, &answer)
	switch {
	case refusedWith(err, http.StatusForbidden), refusedWith(err, http.StatusConflict):
		resp.Diagnostics.AddWarning(unchecked, err.Error())
	case err != nil:
		resp.Diagnostics.AddError("Kubehenge refuses the change", err.Error())
	}
	for _, c := range answer.Changes {
		if effect := map[string]string{"workers": "replaces the workers", "all": "replaces all nodes"}[c.Effect]; effect != "" {
			resp.Diagnostics.AddWarning("Kubehenge", c.Setting+" "+effect+".")
		}
	}
	for _, w := range answer.Warnings {
		resp.Diagnostics.AddWarning("Kubehenge", w)
	}
}
