package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func (o *clusterOptions) serviceCommands() []*cobra.Command {
	registry := &cobra.Command{
		Use:   "shared-registry NAME on|off",
		Short: "Set whether a cluster pulls images through the services cluster's registry",
		Long: `Set whether a cluster pulls images through the services cluster's registry.

Talos nodes take the change while they run. Other nodes take it when they are next replaced, or at
once with "kubehenge cluster apply-services". A node falls back to the registry itself when the
mirror does not answer.`,
		Example: "  kubehenge cluster shared-registry web on",
		Args:    argsSay(cobra.ExactArgs(2), "give the cluster's name and on or off"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[1] != "on" && args[1] != "off" {
				return errors.New("give on or off")
			}
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			shared, generation, err := o.variableOf(cmd.Context(), path, provisioner.SharedServicesVariable)
			if err != nil {
				return err
			}
			shared["registry"] = args[1] == "on"
			vars := map[string]any{provisioner.SharedServicesVariable: shared}
			return o.change(withGeneration(cmd.Context(), generation), cmd.OutOrStdout(), args[0], map[string]any{variablesKey: vars})
		},
	}
	o.namespaceFlag(registry.Flags())
	o.changeFlags(registry.Flags())

	apply := &cobra.Command{
		Use:   "apply-services NAME",
		Short: "Replace the cluster's nodes now so that they take up the shared services",
		Long: `Replace the cluster's nodes now so that they take up the shared services.

The nodes are replaced one at a time, as an upgrade does, and a few clusters at a time. An upgrade
window is waited for.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if _, err = o.call(cmd.Context(), http.MethodPost, path+"/services-apply", nil); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "cluster %s takes up the shared services\n", args[0])
			return nil
		},
	}
	o.namespaceFlag(apply.Flags())
	return []*cobra.Command{registry, apply}
}

type servicesClientRow struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Registry  bool   `json:"registry"`
	State     string `json:"state"`
	Message   string `json:"message"`
	Why       string `json:"why"`
	Own       string `json:"own"`
}

func newServicesPlanCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "plan",
		Short:   "List the clusters that can use the shared services, and why one cannot",
		Example: "  kubehenge services plan",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var rows []servicesClientRow
			if err := askServices(cmd, http.MethodGet, servicesAPI+"/plan", &rows); err != nil {
				return err
			}
			return printServicesClients(cmd.OutOrStdout(), rows)
		},
	}
}

func printServicesClients(out io.Writer, rows []servicesClientRow) error {
	for _, row := range rows {
		registry := "off"
		if row.Registry {
			registry = "on"
		}
		line := fmt.Sprintf("%s/%s  registry %s", row.Namespace, row.Name, registry)
		for _, part := range []string{row.State, row.Message, row.Why, row.Own} {
			if part != "" {
				line += "  " + part
			}
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return wrapPrint(err)
		}
	}
	return nil
}
