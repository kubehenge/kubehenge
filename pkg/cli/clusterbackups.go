package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

// backupListed is one backup in the interface's answer.
type backupListed struct {
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	Scheduled bool   `json:"scheduled"`
	Started   string `json:"started"`
	Expires   string `json:"expires"`
	From      string `json:"from"`
}

// backupsCommand lists a cluster's Velero backups, as the interface's Backups view does, so that a
// restore can name one.
func (o *clusterOptions) backupsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backups",
		Short: "List a cluster's backups",
	}
	o.namespaceFlag(cmd.PersistentFlags())
	list := &cobra.Command{
		Use:   "list NAME",
		Short: "List the cluster's backups, newest first, with the names restore takes",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.listBackups(cmd.Context(), cmd.OutOrStdout(), args[0])
		},
	}
	list.Flags().StringVarP(&o.output, "output", "o", "", "json or yaml for the interface's whole answer, or empty for a table")
	cmd.AddCommand(list)
	return cmd
}

func (o *clusterOptions) listBackups(ctx context.Context, out io.Writer, name string) error {
	if o.output != "" && o.output != "json" && o.output != "yaml" {
		return fmt.Errorf("--output is json, yaml or nothing, not %q", o.output)
	}
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	body, err := o.call(ctx, http.MethodGet, path+"/backups", nil)
	if err != nil {
		return err
	}
	switch o.output {
	case "json":
		return writeIndented(out, body)
	case "yaml":
		doc, err := yaml.JSONToYAML(body)
		if err != nil {
			return fmt.Errorf("writing the backups as YAML: %w", err)
		}
		_, err = out.Write(doc)
		return writeErr(err)
	}
	var answer struct {
		Enabled bool           `json:"enabled"`
		Message string         `json:"message"`
		Backups []backupListed `json:"backups"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return fmt.Errorf("reading the backups: %w", err)
	}
	if !answer.Enabled {
		_, err = fmt.Fprintf(out, "backups are off for cluster %s\n", name)
		return writeErr(err)
	}
	if answer.Message != "" {
		_, _ = fmt.Fprintln(out, answer.Message)
	}
	w := tabwriter.NewWriter(out, 0, 0, columnGap, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tPHASE\tBY\tSTARTED\tEXPIRES")
	for _, b := range answer.Backups {
		by := "request"
		if b.Scheduled {
			by = "schedule"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", b.Name, b.Phase, by, dash(b.Started), dash(b.Expires))
	}
	return writeErr(w.Flush())
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
