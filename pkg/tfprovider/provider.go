// Package tfprovider is the Terraform/OpenTofu provider, a client of Kubehenge's interface.
package tfprovider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"

	"github.com/kubehenge/kubehenge/pkg/client"
)

type kubehenge struct{}

func New() provider.Provider { return kubehenge{} } //nolint:ireturn // what providerserver.Serve takes

func (kubehenge) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "kubehenge"
}

func (kubehenge) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{Description: "Kubernetes clusters on Proxmox VE through Kubehenge. " +
		"Set " + client.URLEnv + " and " + client.TokenEnv + ", and " + client.CAEnv + " for a private CA."}
}

func (kubehenge) Configure(ctx context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	api, err := client.FromEnv(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Kubehenge's interface", err.Error())
		return
	}
	resp.ResourceData = api
}

func (kubehenge) DataSources(context.Context) []func() datasource.DataSource { return nil }

func (kubehenge) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{func() resource.Resource { return &clusterResource{} }}
}
