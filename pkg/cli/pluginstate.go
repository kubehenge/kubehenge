package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrl "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const pluginNameUsage = "give the plugin's name, such as headlamp"

type pluginStore struct {
	kube      client.Client
	namespace string
}

func pluginStoreFor(namespace string) (pluginStore, error) {
	cfg, err := ctrl.GetConfig()
	if clientcmd.IsEmptyConfig(err) {
		return pluginStore{}, errors.New("set KUBECONFIG to the management cluster's kubeconfig, which holds the Plugin objects")
	}
	if err != nil {
		return pluginStore{}, fmt.Errorf("the management cluster's API (KUBECONFIG): %w", err)
	}
	kube, err := managementKube(cfg)
	if err != nil {
		return pluginStore{}, err
	}
	return pluginStore{kube: kube, namespace: namespace}, nil
}

// change edits a plugin and prints what was asked.
func (s pluginStore) change(ctx context.Context, out io.Writer, name string, edit provisioner.PluginEdit) error {
	said, err := provisioner.ChangePlugin(ctx, s.kube, s.namespace, name, edit)
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	_, err = fmt.Fprintln(out, said)
	return wrapPrint(err)
}

func pluginStep(p *provisioner.Plugin) string {
	s := &p.Status
	switch s.Step {
	case provisioner.PluginStepFirst:
		if s.FirstCluster == "" {
			return s.Candidate + " waiting for a cluster"
		}
		return "trying " + s.Candidate + " on " + s.FirstCluster
	case provisioner.PluginStepOthers:
		return "rolling out " + s.Version
	case provisioner.PluginStepHeld:
		return s.Candidate + " stopped"
	}
	if p.Spec.Version != "" {
		return "staying on " + p.Spec.Version
	}
	if s.Available != "" {
		return s.Available + " available"
	}
	return ""
}

func listPlugins(out io.Writer, plugins []*provisioner.Plugin) error {
	w := tabwriter.NewWriter(out, 0, 0, columnGap, ' ', 0)
	if _, err := fmt.Fprintln(w, "NAME\tVERSION\tSTATE"); err != nil {
		return wrapPrint(err)
	}
	for _, p := range plugins {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", p.Metadata.Name, p.Status.Version, pluginStep(p)); err != nil {
			return wrapPrint(err)
		}
	}
	return wrapPrint(w.Flush())
}

func showPlugin(out io.Writer, p *provisioner.Plugin) error {
	s := &p.Status
	checked, read := "", ""
	if s.Checked != nil {
		checked = s.Checked.UTC().Format(pluginTimeFormat)
	}
	if s.Read != nil {
		read = s.Read.UTC().Format(pluginTimeFormat)
	}
	lines := make([][2]string, 0, pluginLines+len(s.Held))
	lines = append(lines, [][2]string{
		{"Name", p.Metadata.Name},
		{"Version", s.Version},
		{"Previous", s.Previous},
		{"State", pluginStep(p)},
		{"Stays on", p.Spec.Version},
		{"Waiting", s.Available},
		{"Checked", checked},
		{"Read", read},
		{"Last look", s.Look},
		{"Notes", s.Message},
	}...)
	if p.Spec.Index != "" {
		lines = append(lines, [2]string{"Updates", p.Updates()}, [2]string{"Changes", s.ChangeNote()})
	}
	for _, h := range s.Held {
		lines = append(lines, [2]string{"Stopped", h.Version + " on " + h.Cluster + ": " + h.Reason})
	}
	for _, l := range lines {
		if l[1] == "" {
			continue
		}
		if _, err := fmt.Fprintf(out, "%-10s %s\n", l[0], l[1]); err != nil {
			return wrapPrint(err)
		}
	}
	return nil
}

const (
	pluginLines      = 12
	pluginTimeFormat = "2006-01-02 15:04 UTC"
)

func newPluginStateCommands() []*cobra.Command {
	var namespace string
	list := &cobra.Command{
		Use:   "list",
		Short: "List the plugins and the versions they run",
		Args:  argsSay(cobra.NoArgs, "list takes no argument"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := pluginStoreFor(namespace)
			if err != nil {
				return err
			}
			plugins, err := provisioner.ListPlugins(cmd.Context(), s.kube, s.namespace)
			if err != nil {
				return err //nolint:wrapcheck // says what failed
			}
			return listPlugins(cmd.OutOrStdout(), plugins)
		},
	}
	show := &cobra.Command{
		Use:   "show NAME",
		Short: "Show a plugin's version, state and stopped versions",
		Args:  argsSay(cobra.ExactArgs(1), pluginNameUsage),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := pluginStoreFor(namespace)
			if err != nil {
				return err
			}
			p, err := provisioner.ReadPlugin(cmd.Context(), s.kube, s.namespace, provisioner.OfficialPlugin(args[0]))
			if err != nil {
				return err //nolint:wrapcheck // names the plugin
			}
			return showPlugin(cmd.OutOrStdout(), p)
		},
	}
	hold := &cobra.Command{
		Use:   "hold NAME [VERSION]",
		Short: "Keep a plugin at one version, the one it runs unless VERSION names another",
		Args:  argsSay(cobra.RangeArgs(1, 2), "give the plugin's name and, if another than it runs, the version"),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := pluginStoreFor(namespace)
			if err != nil {
				return err
			}
			version := ""
			if len(args) > 1 {
				version = args[1]
			}
			return s.change(cmd.Context(), cmd.OutOrStdout(), args[0], provisioner.HoldPlugin(cmd.Context(), s.kube, version))
		},
	}
	changes := []struct {
		use, short string
		edit       provisioner.PluginEdit
	}{
		{"unhold NAME", "Let a held plugin take new versions again", provisioner.UnholdPlugin},
		{"update NAME", "Take the version that waits for you, one cluster first", provisioner.UpdatePlugin},
		{"retry NAME", "Try a stopped version again", provisioner.RetryPlugin},
		{"rollback NAME", "Go back to the version before and hold it", provisioner.RollBackPlugin},
	}
	updates := &cobra.Command{
		Use:   "updates NAME ask|all|never",
		Short: "Choose how an outside plugin takes patch versions",
		Args:  argsSay(cobra.ExactArgs(2), "give the plugin's name and ask, all or never"),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := pluginStoreFor(namespace)
			if err != nil {
				return err
			}
			return s.change(cmd.Context(), cmd.OutOrStdout(), args[0], provisioner.SetPluginUpdates(args[1]))
		},
	}
	read := []*cobra.Command{list, show, hold, updates}
	commands := append(make([]*cobra.Command, 0, len(read)+len(changes)), read...)
	for _, c := range changes {
		commands = append(commands, &cobra.Command{
			Use:   c.use,
			Short: c.short,
			Args:  argsSay(cobra.ExactArgs(1), pluginNameUsage),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := pluginStoreFor(namespace)
				if err != nil {
					return err
				}
				return s.change(cmd.Context(), cmd.OutOrStdout(), args[0], c.edit)
			},
		})
	}
	for _, c := range commands {
		c.Flags().StringVar(&namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	}
	return commands
}
