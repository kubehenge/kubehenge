// Command terraform-provider-kubehenge is the Terraform/OpenTofu provider for Kubehenge.
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/kubehenge/kubehenge/pkg/tfprovider"
)

func main() {
	opts := providerserver.ServeOpts{Address: "registry.terraform.io/kubehenge/kubehenge"}
	if err := providerserver.Serve(context.Background(), tfprovider.New, opts); err != nil {
		slog.Error("serving the provider", "error", err)
		os.Exit(1)
	}
}
