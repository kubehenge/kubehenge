package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type pluginExport struct {
	namespace, version, output, to string
	list                           bool
}

func (o *pluginExport) run(cmd *cobra.Command, args []string) error {
	if o.output != "" && o.output != outputYAML || o.output != "" && o.list {
		return errors.New("give one of --list and -o yaml")
	}
	raw, err := os.ReadFile(args[0])
	switch {
	case err == nil:
		return o.fromFile(cmd, raw)
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("the plugin file: %w", err)
	}
	s, err := outsideStore(o.namespace)
	if err != nil {
		return err
	}
	if o.list {
		f, held := s.HeldFile(cmd.Context(), args[0], o.version)
		if held != nil {
			return held //nolint:wrapcheck // says what failed
		}
		return listMirrored(cmd.Context(), cmd.OutOrStdout(), f, s.ChartVia(cmd.Context(), ""))
	}
	e, err := s.Export(cmd.Context(), args[0], o.version)
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	if o.output == outputYAML {
		return printManifests(cmd, s, e)
	}
	return o.write(cmd, e)
}

// fromFile lists or turns into manifests a plugin file or an exported one on this machine.
func (o *pluginExport) fromFile(cmd *cobra.Command, raw []byte) error {
	e, exportedFile, err := plugin.ParseExport(raw)
	switch {
	case err != nil:
		return err //nolint:wrapcheck // says what failed
	case o.list:
		var f *plugin.File
		if exportedFile {
			f, err = provisioner.PluginStore{}.VerifiedExport(e)
		} else {
			f, err = listedFile(raw)
		}
		if err != nil {
			return err
		}
		return listMirrored(cmd.Context(), cmd.OutOrStdout(), f, plugin.Via{})
	case o.output == outputYAML && exportedFile:
		s, err := outsideStore(o.namespace)
		if err != nil {
			return err
		}
		return printManifests(cmd, s, e)
	}
	return errors.New("a file takes --list, or -o yaml when it is an exported one")
}

// listedFile is a plugin file that passes the check, from outside or official.
func listedFile(raw []byte) (*plugin.File, error) {
	f, faults := plugin.Check(raw, plugin.Outside)
	if len(faults) > 0 {
		f, faults = plugin.Check(raw, plugin.Official)
	}
	if len(faults) > 0 {
		return nil, fmt.Errorf("the plugin file: %s", faults[0].String())
	}
	return f, nil
}

func printManifests(cmd *cobra.Command, s provisioner.PluginStore, e *plugin.Export) error {
	manifests, err := s.Manifests(cmd.Context(), e)
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	_, err = cmd.OutOrStdout().Write(manifests)
	return wrapPrint(err)
}

func (o *pluginExport) write(cmd *cobra.Command, e *plugin.Export) error {
	raw, err := e.Marshal()
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	if o.to == "-" {
		_, err = cmd.OutOrStdout().Write(raw)
		return wrapPrint(err)
	}
	to := o.to
	if to == "" {
		to = e.Name + "-" + e.Version + ".plugin-export.yaml"
	}
	if err = os.WriteFile(to, raw, signatureMode); err != nil { //nolint:gosec // signed content, no secret
		return fmt.Errorf("the exported plugin: %w", err)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), "wrote", to)
	return wrapPrint(err)
}

// listMirrored prints every chart and image the plugin downloads, one per line.
func listMirrored(ctx context.Context, out io.Writer, f *plugin.File, via plugin.Via) error {
	var charts []string
	line := func(repository, chart, version string) {
		charts = append(charts, strings.TrimSuffix(repository, "/")+"/"+chart+":"+version)
	}
	if f.Addon != nil {
		for i := range f.Addon.Charts {
			c := &f.Addon.Charts[i]
			line(c.Repository, c.Chart, c.Version)
		}
	}
	for key := range f.Pins {
		line(f.Pins[key].Repository, f.Pins[key].Chart, f.Pins[key].Version)
	}
	slices.Sort(charts)
	found := plugin.ReachOf(ctx, f, via)
	for _, item := range append(slices.Compact(charts), found.Images...) {
		if _, err := fmt.Fprintln(out, item); err != nil {
			return wrapPrint(err)
		}
	}
	if len(found.Unread) > 0 {
		return fmt.Errorf("could not read %s: its images are missing here", strings.Join(found.Unread, ", "))
	}
	return nil
}

func newPluginExportCommand() *cobra.Command {
	o := &pluginExport{}
	cmd := &cobra.Command{
		Use:   "export NAME|FILE",
		Short: "Write a plugin as one file to install without internet",
		Long: `Write a plugin the management cluster holds (KUBECONFIG) as one file, with its signature and key,
which "kubehenge plugin install" takes on another management cluster.

--list prints every chart and image to mirror instead, also of a plugin file on this machine.
-o yaml prints the objects installing it makes, to commit for GitOps.`,
		Args: argsSay(cobra.ExactArgs(1), "give the plugin's name or its file"),
		RunE: o.run,
	}
	cmd.Flags().StringVar(&o.version, "version", "", "a version it holds, the one it runs when left out")
	cmd.Flags().BoolVar(&o.list, "list", false, "print the charts and images to mirror")
	cmd.Flags().StringVarP(&o.output, "output", "o", "", "yaml prints the manifests for GitOps")
	cmd.Flags().StringVarP(&o.to, "file", "f", "", "the file to write, - for standard output")
	cmd.Flags().StringVar(&o.namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	return cmd
}
