package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	pluginKeyUsage      = "the Ed25519 public key it is signed with, in base64"
	pluginSettingsUsage = "a YAML or JSON file of the plugin's settings"
)

func outsideStore(namespace string) (provisioner.PluginStore, error) {
	s, err := pluginStoreFor(namespace)
	return provisioner.PluginStore{Kube: s.kube, Namespace: s.namespace}, err
}

// pluginSettings reads the settings file, none when no file is named.
func pluginSettings(name string) (map[string]any, error) {
	if name == "" {
		return nil, nil //nolint:nilnil // no settings
	}
	raw, err := os.ReadFile(name) //nolint:gosec // the file the user names
	if err != nil {
		return nil, fmt.Errorf("the settings: %w", err)
	}
	var settings map[string]any
	if err = yaml.UnmarshalStrict(raw, &settings); err != nil {
		return nil, fmt.Errorf("the settings in %s: %w", name, err)
	}
	return settings, nil
}

type pluginInstall struct{ namespace, index, key string }

func (o *pluginInstall) run(cmd *cobra.Command, args []string) error {
	e, exportedFile, err := o.export(args[0])
	if err != nil {
		return err
	}
	if !exportedFile && (o.index == "") == (o.key == "") {
		return errors.New("give --index for a plugin an index lists, --key for a signed plugin file, or an exported file")
	}
	s, err := outsideStore(o.namespace)
	if err != nil {
		return err
	}
	name := args[0]
	switch {
	case exportedFile:
		name, err = o.installExport(cmd, s, e)
	case o.index == "":
		name, err = o.installFile(cmd, s, args[0])
	default:
		err = o.installListed(cmd, s, name)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "installed %s; \"kubehenge cluster plugin add\" switches it on for a cluster\n", name)
	return wrapPrint(err)
}

// export is the exported plugin the argument names, if it is one.
func (o *pluginInstall) export(file string) (*plugin.Export, bool, error) {
	if o.index != "" {
		return nil, false, nil
	}
	raw, err := os.ReadFile(file) //nolint:gosec // the file the user names
	if err != nil {
		return nil, false, nil //nolint:nilerr // the file path reports it
	}
	e, ok, err := plugin.ParseExport(raw)
	if ok && err == nil && o.key != "" && o.key != e.PublicKey {
		err = errors.New("the exported file carries another key than --key")
	}
	return e, ok, err
}

func (o *pluginInstall) installExport(cmd *cobra.Command, s provisioner.PluginStore, e *plugin.Export) (string, error) {
	found, err := s.ReviewExport(cmd.Context(), e, s.ChartVia(cmd.Context(), ""))
	if err != nil {
		return "", err //nolint:wrapcheck // says what failed
	}
	if err = sayReview(cmd, &found); err != nil {
		return "", err
	}
	if found.KeyChanged && o.key == "" {
		return "", fmt.Errorf("another key signs %s than the installed one: --key %s accepts it", e.Name, e.PublicKey)
	}
	return s.InstallExport(cmd.Context(), e) //nolint:wrapcheck // says what failed
}

// sayReview prints the page before an install.
func sayReview(cmd *cobra.Command, found *provisioner.PluginReview) error {
	var lines []string
	if found.Replaces != "" {
		lines = append(lines, "Replaces "+found.Replaces)
	}
	if found.KeyChanged {
		lines = append(lines, "Warning: another key signs it than the installed one.")
	}
	if found.NewKey != "" {
		lines = append(lines, "New key to trust: "+found.NewKey)
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
			return wrapPrint(err)
		}
	}
	return sayReach(cmd, &found.Reach)
}

func (o *pluginInstall) installListed(cmd *cobra.Command, s provisioner.PluginStore, name string) error {
	raw, err := s.Listed(cmd.Context(), o.index, name)
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	reviewed, err := sayInstalled(cmd, s, raw, "", &provisioner.PluginSpec{Index: o.index})
	if err != nil {
		return err
	}
	return s.InstallListed(cmd.Context(), o.index, name, reviewed) //nolint:wrapcheck // says what failed
}

// sayInstalled prints what the page before an install shows.
func sayInstalled(cmd *cobra.Command, s provisioner.PluginStore, raw []byte, signature string, from *provisioner.PluginSpec) (provisioner.Reviewed, error) {
	f, faults := plugin.Check(raw, plugin.Outside)
	if len(faults) > 0 {
		return provisioner.Reviewed{}, fmt.Errorf("the plugin file: %s", faults[0].String())
	}
	found := provisioner.PluginReview{Name: f.Name}
	if err := s.Compare(cmd.Context(), &found, raw, signature, from); err != nil {
		return provisioner.Reviewed{}, err //nolint:wrapcheck // says what failed
	}
	found.Reach = plugin.ReachOf(cmd.Context(), f, s.ChartVia(cmd.Context(), ""))
	return provisioner.ReviewedFile(f, raw), sayReview(cmd, &found)
}

func (o *pluginInstall) installFile(cmd *cobra.Command, s provisioner.PluginStore, file string) (string, error) {
	raw, err := os.ReadFile(file) //nolint:gosec // the file the user names
	if err != nil {
		return "", fmt.Errorf("the plugin file: %w", err)
	}
	signature, err := os.ReadFile(file + ".sig") //nolint:gosec // its signature beside it
	if err != nil {
		return "", fmt.Errorf("the plugin file's signature: %w", err)
	}
	signed := strings.TrimSpace(string(signature))
	if _, err = sayInstalled(cmd, s, raw, signed, &provisioner.PluginSpec{PublicKey: o.key}); err != nil {
		return "", err
	}
	return s.InstallFile(cmd.Context(), raw, signed, o.key) //nolint:wrapcheck // says what failed
}

func newPluginInstallCommand() *cobra.Command {
	o := &pluginInstall{}
	cmd := &cobra.Command{
		Use:   "install NAME|FILE",
		Short: "Install a plugin from outside",
		Long: `Install a plugin an added index lists, by its name and --index, a file "kubehenge plugin export"
wrote, or a signed plugin file, with its publisher's --key and its signature beside it as
<plugin.yaml>.sig. Its charts get full rights in each cluster it is switched on for.`,
		Args: argsSay(cobra.ExactArgs(1), "give the plugin's name or its file"),
		RunE: o.run,
	}
	cmd.Flags().StringVar(&o.index, "index", "", "the added index that lists the plugin")
	cmd.Flags().StringVar(&o.key, "key", "", pluginKeyUsage)
	cmd.Flags().StringVar(&o.namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	return cmd
}

func newPluginRemoveCommand() *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   removeNameUse,
		Short: "Remove a plugin from outside that no cluster uses",
		Args:  argsSay(cobra.ExactArgs(1), pluginNameUsage),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := outsideStore(namespace)
			if err != nil {
				return err
			}
			if err = s.Remove(cmd.Context(), args[0]); err != nil {
				return err //nolint:wrapcheck // says what failed
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "removed", args[0])
			return wrapPrint(err)
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	return cmd
}

type pluginTry struct{ namespace, cluster, settings string }

func (o *pluginTry) run(cmd *cobra.Command, args []string) error {
	namespace, name, ok := strings.Cut(o.cluster, "/")
	if !ok {
		return errors.New("give the cluster as --cluster NAMESPACE/NAME")
	}
	file := pluginFile
	if len(args) > 0 {
		file = args[0]
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("the plugin file: %w", err)
	}
	settings, err := pluginSettings(o.settings)
	if err != nil {
		return err
	}
	s, err := outsideStore(o.namespace)
	if err != nil {
		return err
	}
	tried, err := s.Try(cmd.Context(), release.Version, client.ObjectKey{Namespace: namespace, Name: name}, raw, settings)
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "trying %s on %s; \"kubehenge cluster plugin remove %s %s\" removes it\n",
		tried, o.cluster, name, tried)
	return wrapPrint(err)
}

func newPluginTryCommand() *cobra.Command {
	o := &pluginTry{}
	cmd := &cobra.Command{
		Use:   "try [FILE]",
		Short: "Install a plugin file, signed or not, on one cluster",
		Long: `Install a plugin file, plugin.yaml unless FILE names another, on one cluster alone, through the
management cluster's API (KUBECONFIG). Run it again to apply a changed file. Removing the plugin from
the cluster removes its add-on and the file.`,
		Args: argsSay(cobra.MaximumNArgs(1), pluginFileUsage),
		RunE: o.run,
	}
	cmd.Flags().StringVar(&o.cluster, "cluster", "", "the cluster to try it on, as NAMESPACE/NAME")
	cmd.Flags().StringVar(&o.settings, "settings", "", pluginSettingsUsage)
	cmd.Flags().StringVar(&o.namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	return cmd
}

func listPluginIndexes(cmd *cobra.Command, s provisioner.PluginStore) error {
	indexes, err := provisioner.ListPluginIndexes(cmd.Context(), s.Kube, s.Namespace)
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, columnGap, ' ', 0)
	if _, err = fmt.Fprintln(w, "INDEX\tPLUGIN\tADDRESS"); err != nil {
		return wrapPrint(err)
	}
	for _, index := range indexes {
		offers, err := s.Offers(cmd.Context(), index.Metadata.Name)
		if err != nil {
			return err //nolint:wrapcheck // says what failed
		}
		names := make([]string, 0, len(offers))
		for _, e := range offers {
			names = append(names, e.Name)
		}
		if len(names) == 0 {
			names = []string{"-"}
		}
		for _, name := range names {
			if _, err = fmt.Fprintf(w, "%s\t%s\t%s\n", index.Metadata.Name, name, index.Spec.URL); err != nil {
				return wrapPrint(err)
			}
		}
	}
	return wrapPrint(w.Flush())
}

func newPluginIndexCommand() *cobra.Command {
	var namespace, key string
	cmd := &cobra.Command{Use: "index", Short: "Add, list and remove plugin indexes from outside"}
	add := &cobra.Command{
		Use:   "add NAME URL",
		Short: "Add an index by its address and the key it is signed with",
		Args:  argsSay(cobra.ExactArgs(2), "give the index a name and its https address"),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := outsideStore(namespace)
			if err != nil {
				return err
			}
			if err = s.AddIndex(cmd.Context(), args[0], args[1], key); err != nil {
				return err //nolint:wrapcheck // says what failed
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "added", args[0])
			return wrapPrint(err)
		},
	}
	add.Flags().StringVar(&key, "key", "", pluginKeyUsage)
	list := &cobra.Command{
		Use:   "list",
		Short: "List the added indexes and the plugins they offer",
		Args:  argsSay(cobra.NoArgs, "list takes no argument"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := outsideStore(namespace)
			if err != nil {
				return err
			}
			return listPluginIndexes(cmd, s)
		},
	}
	remove := &cobra.Command{
		Use:   "remove NAME",
		Short: "Remove an index; what was installed from it stays",
		Args:  argsSay(cobra.ExactArgs(1), "give the index's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := outsideStore(namespace)
			if err != nil {
				return err
			}
			if err = s.RemoveIndex(cmd.Context(), args[0]); err != nil {
				return err //nolint:wrapcheck // says what failed
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "removed", args[0])
			return wrapPrint(err)
		},
	}
	cmd.PersistentFlags().StringVar(&namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	cmd.AddCommand(add, list, remove)
	return cmd
}
