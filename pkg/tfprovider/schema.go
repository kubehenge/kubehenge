package tfprovider

import (
	"context"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	createWait = time.Hour
	updateWait = 2 * time.Hour
	deleteWait = time.Hour
)

type model struct {
	ID                   types.String   `tfsdk:"id"`
	Name                 types.String   `tfsdk:"name"`
	Namespace            types.String   `tfsdk:"namespace"`
	Distribution         types.String   `tfsdk:"distribution"`
	Version              types.String   `tfsdk:"version"`
	ControlPlaneReplicas types.Int64    `tfsdk:"control_plane_replicas"`
	Pools                types.Map      `tfsdk:"pools"`
	Variables            types.String   `tfsdk:"variables"`
	Endpoint             types.String   `tfsdk:"endpoint"`
	Ready                types.Bool     `tfsdk:"ready"`
	Timeouts             timeouts.Value `tfsdk:"timeouts"`
}

type poolModel struct {
	Replicas    types.Int64       `tfsdk:"replicas"`
	Autoscaling *autoscalingModel `tfsdk:"autoscaling"`
	Cores       types.Int64       `tfsdk:"cores"`
	MemoryMiB   types.Int64       `tfsdk:"memory_mib"`
	DiskGiB     types.Int64       `tfsdk:"disk_gib"`
	Labels      map[string]string `tfsdk:"labels"`
	Taints      []taintModel      `tfsdk:"taints"`
	Timeouts    *nodeTimeoutModel `tfsdk:"timeouts"`
}

type autoscalingModel struct {
	Min int32 `json:"min" tfsdk:"min"`
	Max int32 `json:"max" tfsdk:"max"`
}

type taintModel struct {
	Key    string       `tfsdk:"key"`
	Value  types.String `tfsdk:"value"`
	Effect string       `tfsdk:"effect"`
}

type nodeTimeoutModel struct {
	Drain        types.Int64 `tfsdk:"drain_seconds"`
	VolumeDetach types.Int64 `tfsdk:"volume_detach_seconds"`
	Deletion     types.Int64 `tfsdk:"deletion_seconds"`
}

func required(description string) schema.StringAttribute {
	return schema.StringAttribute{Required: true, Description: description}
}

func optionalNumber(description string) schema.Int64Attribute {
	return schema.Int64Attribute{Optional: true, Description: description}
}

func poolAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"replicas": optionalNumber("Workers of a pool that is not autoscaled."),
		"autoscaling": schema.SingleNestedAttribute{Optional: true, Attributes: map[string]schema.Attribute{
			"min": schema.Int64Attribute{Required: true},
			"max": schema.Int64Attribute{Required: true},
		}},
		"cores":      optionalNumber("Cores of each worker."),
		"memory_mib": optionalNumber("Memory of each worker."),
		"disk_gib":   optionalNumber("Disk of each worker."),
		"labels":     schema.MapAttribute{Optional: true, ElementType: types.StringType},
		"taints": schema.ListNestedAttribute{Optional: true, NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"key":    schema.StringAttribute{Required: true},
			"value":  schema.StringAttribute{Optional: true},
			"effect": schema.StringAttribute{Required: true},
		}}},
		"timeouts": schema.SingleNestedAttribute{Optional: true, Attributes: map[string]schema.Attribute{
			"drain_seconds":         optionalNumber("How long a node may take to drain."),
			"volume_detach_seconds": optionalNumber("How long a node's volumes may take to detach."),
			"deletion_seconds":      optionalNumber("How long a node's deletion may take."),
		}},
	}
}

func (*clusterResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	kept := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{Description: "A Kubernetes cluster.", Attributes: map[string]schema.Attribute{
		"id":                     schema.StringAttribute{Computed: true, PlanModifiers: kept, Description: "namespace/name."},
		"name":                   required("The cluster's name. It cannot change."),
		"namespace":              required("The cluster's namespace. It cannot change."),
		"distribution":           required("kubeadm, rke2, k3s or talos. It cannot change."),
		"version":                required("The oldest Kubernetes version to run. Automatic upgrades may go past it."),
		"control_plane_replicas": schema.Int64Attribute{Required: true, Description: "1, 3, 5 or 7."},
		"pools":                  schema.MapNestedAttribute{Required: true, NestedObject: schema.NestedAttributeObject{Attributes: poolAttributes()}},
		"variables": schema.StringAttribute{
			Optional:    true,
			Description: "The cluster's settings as one JSON object, named as on the cluster class.",
		},
		"endpoint": schema.StringAttribute{Computed: true, PlanModifiers: kept},
		"ready":    schema.BoolAttribute{Computed: true, Description: "False while the provider's own wait is unfinished."},
		"timeouts": timeouts.Attributes(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
	}}
}
