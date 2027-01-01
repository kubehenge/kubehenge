package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

type backupListed struct {
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	Scheduled bool   `json:"scheduled"`
	Started   string `json:"started"`
	Expires   string `json:"expires"`
	From      string `json:"from"`
	Target    string `json:"target"`
}

func (o *clusterOptions) backupsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backups",
		Short: "List a cluster's backups",
	}
	o.namespaceFlag(cmd.PersistentFlags())
	list := &cobra.Command{
		Use:   listClusterUse,
		Short: "List the cluster's backups, newest first, with the names restore takes",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.listBackups(cmd.Context(), cmd.OutOrStdout(), args[0])
		},
	}
	outputFlag(list.Flags(), &o.output, "print the interface's whole answer as json or yaml, else a table")
	cmd.AddCommand(list)
	return cmd
}

func (o *clusterOptions) listBackups(ctx context.Context, out io.Writer, name string) error {
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	body, err := o.call(ctx, http.MethodGet, path+"/backups", nil)
	if err != nil {
		return err
	}
	switch o.output {
	case outputJSON:
		return writeIndented(out, body)
	case outputYAML:
		doc, yerr := yaml.JSONToYAML(body)
		if yerr != nil {
			return fmt.Errorf("writing the backups as YAML: %w", yerr)
		}
		_, yerr = out.Write(doc)
		return writeErr(yerr)
	}
	var answer struct {
		Enabled bool           `json:"enabled"`
		Message string         `json:"message"`
		Backups []backupListed `json:"backups"`
	}
	if err = json.Unmarshal(body, &answer); err != nil {
		return fmt.Errorf("reading the backups: %w", err)
	}
	if !answer.Enabled {
		_, err = fmt.Fprintf(out, "backups are off for cluster %s\n", name)
		return writeErr(err)
	}
	if answer.Message != "" {
		_, _ = fmt.Fprintln(out, answer.Message)
	}
	return writeBackups(out, answer.Backups)
}

func writeBackups(out io.Writer, backups []backupListed) error {
	targets := slices.ContainsFunc(backups, func(b backupListed) bool { return b.Target != "" })
	w := tabwriter.NewWriter(out, 0, 0, columnGap, ' ', 0)
	row := func(target string, cells ...string) {
		if targets {
			cells = append(cells, target)
		}
		_, _ = fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	row("TARGET", "NAME", "PHASE", "BY", "STARTED", "EXPIRES")
	for _, b := range backups {
		by := "request"
		if b.Scheduled {
			by = "schedule"
		}
		row(dash(b.Target), b.Name, b.Phase, by, dash(b.Started), dash(b.Expires))
	}
	return writeErr(w.Flush())
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
