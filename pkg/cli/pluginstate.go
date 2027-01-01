package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrl "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const pluginNameUsage = "give the plugin's name, such as headlamp"

type pluginStore struct {
	kube      client.Client
	namespace string
}

func officialPlugin(name string) string {
	if strings.Contains(name, ".") {
		return name
	}
	return plugin.ReservedPrefix + name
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

// change edits a plugin, again when the controller wrote it in between, and prints what was asked.
func (s pluginStore) change(ctx context.Context, out io.Writer, name string, edit func(*provisioner.Plugin) (string, error)) error {
	said := ""
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		p, err := provisioner.ReadPlugin(ctx, s.kube, s.namespace, officialPlugin(name))
		if err != nil {
			return err //nolint:wrapcheck // names the plugin
		}
		if said, err = edit(p); err != nil {
			return err
		}
		return provisioner.SavePlugin(ctx, s.kube, p)
	})
	if err != nil {
		return fmt.Errorf("changing the plugin: %w", err)
	}
	_, err = fmt.Fprintln(out, said)
	return wrapPrint(err)
}

func try(p *provisioner.Plugin, version string) {
	if p.Metadata.Annotations == nil {
		p.Metadata.Annotations = map[string]string{}
	}
	p.Metadata.Annotations[provisioner.PluginTryAnnotation] = version
}

func holdPlugin(version string) func(*provisioner.Plugin) (string, error) {
	return func(p *provisioner.Plugin) (string, error) {
		held := version
		if held == "" {
			held = p.Status.Version
		}
		if held == "" {
			return "", fmt.Errorf("%s runs no version yet: name one", p.Metadata.Name)
		}
		p.Spec.Version = held
		return p.Metadata.Name + " held at " + held, nil
	}
}

func unholdPlugin(p *provisioner.Plugin) (string, error) {
	p.Spec.Version = ""
	return p.Metadata.Name + " takes new versions again", nil
}

func retryPlugin(p *provisioner.Plugin) (string, error) {
	held := p.Status.Held
	if len(held) == 0 {
		return "", fmt.Errorf("no version of %s is stopped", p.Metadata.Name)
	}
	version := held[len(held)-1].Version
	try(p, version)
	for _, newer := range []string{p.Status.Candidate, p.Status.Version} {
		if newerVersion(newer, version) {
			return p.Metadata.Name + " " + version + " is no longer stopped, but " + newer + " replaced it, so it is not tried again", nil
		}
	}
	return "trying " + p.Metadata.Name + " " + version + " again", nil
}

func newerVersion(a, b string) bool {
	av, aerr := release.ParseVersion(a)
	bv, berr := release.ParseVersion(b)
	return aerr == nil && berr == nil && bv.Less(av)
}

func updatePlugin(p *provisioner.Plugin) (string, error) {
	if p.Status.Available == "" {
		return "", fmt.Errorf("no version of %s waits for you", p.Metadata.Name)
	}
	try(p, p.Status.Available)
	return "updating " + p.Metadata.Name + " to " + p.Status.Available + ", one cluster first", nil
}

// rollBackPlugin pins the version before: the proven one while another is on trial or stopped.
func rollBackPlugin(p *provisioner.Plugin) (string, error) {
	version := p.Status.Previous
	if p.Status.Candidate != "" {
		version = p.Status.Version
	}
	if version == "" {
		return "", fmt.Errorf("%s has no earlier version to go back to", p.Metadata.Name)
	}
	p.Spec.Version = version
	return p.Metadata.Name + " rolled back and held at " + version, nil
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
		return "held at " + p.Spec.Version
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
	checked := ""
	if s.Checked != nil {
		checked = s.Checked.UTC().Format("2006-01-02 15:04 UTC")
	}
	lines := make([][2]string, 0, pluginLines+len(s.Held))
	lines = append(lines, [][2]string{
		{"Name", p.Metadata.Name},
		{"Version", s.Version},
		{"Previous", s.Previous},
		{"State", pluginStep(p)},
		{"Held at", p.Spec.Version},
		{"Waiting", s.Available},
		{"Checked", checked},
		{"Last look", s.Look},
		{"Notes", s.Message},
	}...)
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

const pluginLines = 9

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
			p, err := provisioner.ReadPlugin(cmd.Context(), s.kube, s.namespace, officialPlugin(args[0]))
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
			return s.change(cmd.Context(), cmd.OutOrStdout(), args[0], holdPlugin(version))
		},
	}
	changes := []struct {
		use, short string
		edit       func(*provisioner.Plugin) (string, error)
	}{
		{"unhold NAME", "Let a held plugin take new versions again", unholdPlugin},
		{"update NAME", "Take the version that waits for you, one cluster first", updatePlugin},
		{"retry NAME", "Try a stopped version again", retryPlugin},
		{"rollback NAME", "Go back to the version before and hold it", rollBackPlugin},
	}
	read := []*cobra.Command{list, show, hold}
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
