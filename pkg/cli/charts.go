package cli

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/charts/kubehenge/plugins"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func newChartsCommand() *cobra.Command {
	var mirrors []string
	cmd := &cobra.Command{
		Use:   "charts VALUES",
		Short: "List the Helm charts Kubehenge installs into clusters, to mirror them",
		Long: `List the Helm charts Kubehenge installs into clusters, each as
<repository>/<name>:<version>@sha256:<digest>, one per line.

VALUES is the values file of Kubehenge's chart, or - for standard input, such as the output of
"helm show values oci://ghcr.io/kubehenge/charts/kubehenge". A site without internet access copies
each chart to a mirror under the same digest and gives the controller the mirror (--chart-mirror).
With --mirror, each line also shows the address the chart is then fetched from.`,
		Args: argsSay(cobra.ExactArgs(1), "give the values file, or - for standard input"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return listCharts(cmd.OutOrStdout(), cmd.ErrOrStderr(), cmd.InOrStdin(), args[0], mirrors)
		},
	}
	cmd.Flags().StringArrayVar(&mirrors, "mirror", nil, "a mirror of a chart repository, as HOST=ADDRESS, to show where each chart then comes from (repeatable)")
	return cmd
}

// addBundled adds the charts the bundled plugins pin, unless the values name them.
func addBundled(found map[string]provisioner.Chart) error {
	for _, name := range provisioner.PluginNames() {
		raw, err := plugins.Files.ReadFile(name + ".yaml")
		if err != nil {
			return fmt.Errorf("the bundled %s plugin: %w", name, err)
		}
		pins, err := provisioner.PinnedPlugin(raw, name)
		if err != nil {
			return fmt.Errorf("the bundled %s plugin: %w", name, err)
		}
		for key, chart := range pins.Charts() {
			if _, listed := found[key]; !listed {
				found[key] = chart
			}
		}
	}
	return nil
}

func listCharts(out, warnings io.Writer, in io.Reader, file string, pairs []string) error {
	var raw []byte
	var err error
	if file == "-" {
		raw, err = io.ReadAll(in)
	} else {
		raw, err = os.ReadFile(file) //nolint:gosec // a file the user names
	}
	if err != nil {
		return fmt.Errorf("reading the values: %w", err)
	}
	found, err := provisioner.ChartsInValues(raw)
	if err != nil {
		return fmt.Errorf("charts: %w", err)
	}
	if err = addBundled(found); err != nil {
		return fmt.Errorf("charts: %w", err)
	}
	mirrors, err := provisioner.ParseChartMirrors(pairs)
	if err != nil {
		return fmt.Errorf("--mirror: %w", err)
	}
	charts := slices.Collect(maps.Values(found))
	if unused := mirrors.Unused(charts); unused != "" {
		if _, err = fmt.Fprintln(warnings, unused); err != nil {
			return fmt.Errorf("writing the warning: %w", err)
		}
	}
	if err = mirrors.Check(charts); err != nil {
		return fmt.Errorf("--mirror: %w", err)
	}
	lines := map[string]string{}
	for i := range charts {
		c := &charts[i]
		line := c.String()
		if mirror := mirrors.Repository(c.Repository); mirror != c.Repository {
			line += "\t" + mirror + "/" + c.Name
		}
		lines[c.String()] = line
	}
	for _, key := range slices.Sorted(maps.Keys(lines)) {
		if _, err = fmt.Fprintln(out, lines[key]); err != nil {
			return fmt.Errorf("writing the list: %w", err)
		}
	}
	return nil
}
