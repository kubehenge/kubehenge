package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"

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
			return o.setShared(cmd, args[0], "registry", args[1])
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
	backups := o.connectCommand("backups", "Back a cluster up to the services cluster's backup store", "backups",
		map[string]any{enabledField: true, "target": provisioner.ServicesTargetName})
	argocd := o.connectCommand("argocd", "Let the services cluster's Argo CD deploy a cluster", "gitops",
		map[string]any{enabledField: true, "engine": "shared"})
	return []*cobra.Command{registry, o.sendingCommand("metrics", "monitoring"), o.sendingCommand("logs", "logs"), backups, argocd, apply}
}

const enabledField = "enabled"

func (o *clusterOptions) connectCommand(service, short, variable string, fields map[string]any) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "shared-" + service + " NAME",
		Short:   short,
		Long:    short + ".",
		Example: "  kubehenge cluster shared-" + service + " web",
		Args:    argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			value, generation, err := o.variableOf(cmd.Context(), path, variable)
			if err != nil {
				return err
			}
			maps.Copy(value, fields)
			return o.change(withGeneration(cmd.Context(), generation), cmd.OutOrStdout(), args[0], map[string]any{variablesKey: map[string]any{variable: value}})
		},
	}
	o.namespaceFlag(cmd.Flags())
	o.changeFlags(cmd.Flags())
	return cmd
}

func (o *clusterOptions) sendingCommand(service, addon string) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "shared-" + service + " NAME on|off",
		Short:   "Set whether a cluster sends its " + service + " to the services cluster",
		Long:    "Set whether a cluster sends its " + service + " to the services cluster.\n\nThe cluster needs the " + addon + " add-on.",
		Example: "  kubehenge cluster shared-" + service + " web on",
		Args:    argsSay(cobra.ExactArgs(2), "give the cluster's name and on or off"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.setShared(cmd, args[0], service, args[1])
		},
	}
	o.namespaceFlag(cmd.Flags())
	o.changeFlags(cmd.Flags())
	return cmd
}

func (o *clusterOptions) setShared(cmd *cobra.Command, name, service, value string) error {
	if value != switchedOn && value != switchedOff {
		return errors.New("give on or off")
	}
	path, err := o.clusterPath(cmd.Context(), name)
	if err != nil {
		return err
	}
	shared, generation, err := o.variableOf(cmd.Context(), path, provisioner.SharedServicesVariable)
	if err != nil {
		return err
	}
	shared[service] = value == switchedOn
	vars := map[string]any{provisioner.SharedServicesVariable: shared}
	return o.change(withGeneration(cmd.Context(), generation), cmd.OutOrStdout(), name, map[string]any{variablesKey: vars})
}

const switchedOn, switchedOff = "on", "off"

type servicesTickRow struct {
	Service   string `json:"service"`
	On        bool   `json:"on"`
	Why       string `json:"why"`
	MemoryMiB int    `json:"memoryMiB"`
}

type servicesClientRow struct {
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	Registry  bool              `json:"registry"`
	State     string            `json:"state"`
	Message   string            `json:"message"`
	Own       string            `json:"own"`
	Ticks     []servicesTickRow `json:"ticks"`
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
	for i := range rows {
		if _, err := fmt.Fprintln(out, servicesClientText(&rows[i])); err != nil {
			return wrapPrint(err)
		}
	}
	return nil
}

type switched bool

func (s switched) String() string {
	if s {
		return switchedOn
	}
	return switchedOff
}

func servicesClientText(row *servicesClientRow) string {
	var text strings.Builder
	fmt.Fprintf(&text, "%s/%s  registry %s", row.Namespace, row.Name, switched(row.Registry))
	for _, part := range []string{row.State, row.Message, row.Own} {
		if part != "" {
			text.WriteString("  " + part)
		}
	}
	for _, tick := range row.Ticks {
		fmt.Fprintf(&text, "\n  %-9s %s", tick.Service, switched(tick.On))
		if tick.MemoryMiB > 0 {
			fmt.Fprintf(&text, "  needs %d MiB", tick.MemoryMiB)
		}
		if tick.Why != "" {
			text.WriteString("  " + tick.Why)
		}
	}
	return text.String()
}
