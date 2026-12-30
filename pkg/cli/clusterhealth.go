package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// healthAnswer is the part of a cluster's health the command prints.
type healthAnswer struct {
	Verdict   string       `json:"verdict"`
	Workload  string       `json:"workload"`
	Attention []healthItem `json:"attention"`
	Events    healthEvents `json:"events"`
}

type healthItem struct {
	Severity string `json:"severity"`
	Section  string `json:"section"`
	What     string `json:"what"`
	Message  string `json:"message"`
	Command  string `json:"command"`
}

type healthEvent struct {
	Type    string    `json:"type"`
	Reason  string    `json:"reason"`
	Object  string    `json:"object"`
	Message string    `json:"message"`
	Last    time.Time `json:"last"`
}

type healthEvents struct {
	Items []healthEvent `json:"items"`
	Error string        `json:"error"`
}

// failedRun is a run the interface lists, which went wrong or is held up.
type failedRun struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	What      string `json:"what"`
	State     string `json:"state"`
	Error     string `json:"error"`
}

const runFailed = "failed"

// ExitError is the status a command ends the process with, when it is not a failure of its own.
type ExitError int

func (ExitError) Error() string { return "" }

// errUnwell is the status of `cluster health` for a cluster that is not healthy.
const errUnwell ExitError = 2

// healthCommand prints what the interface's Health view says of a cluster, with its failed runs.
func (o *clusterOptions) healthCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "health NAME",
		Short: "Show why a cluster is unwell: what needs attention, its failed runs and its warnings",
		Long: `Show what the interface's Health page shows for a cluster: its verdict and everything that needs
attention with the message and the command that fixes it, the errors of its failed or stalled runs,
and the warning events of the last hour. --output prints the health answer whole.

The verdict is the one the Health page gives. The exit status is 0 for a healthy cluster, 2 for any
other and 1 when the command fails.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.health(cmd.Context(), cmd.OutOrStdout(), args[0])
		},
	}
	o.namespaceFlag(cmd.Flags())
	outputFlag(cmd.Flags(), &o.output, "print the interface's whole health answer as json or yaml")
	return cmd
}

func (o *clusterOptions) health(ctx context.Context, out io.Writer, name string) error {
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	body, err := o.call(ctx, http.MethodGet, path+"/health", nil)
	if err != nil {
		return err
	}
	var h healthAnswer
	if err = json.Unmarshal(body, &h); err != nil {
		return fmt.Errorf("reading the health: %w", err)
	}
	raw, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var c clusterState
	if err = json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("reading the cluster: %w", err)
	}
	st := standingOf(&c, &h, time.Now())
	if o.output != "" {
		if err = o.writeBody(out, body); err != nil {
			return err
		}
	} else {
		runs, runsErr := o.failedRuns(ctx, path)
		printHealth(out, name, st, &h, runs, runsErr)
	}
	if st.Group != groupHealthy {
		return errUnwell
	}
	return nil
}

// failedRuns are the failed and stalled runs of the cluster at path, /api/clusters/NAMESPACE/NAME.
func (o *clusterOptions) failedRuns(ctx context.Context, path string) ([]failedRun, error) {
	body, err := o.call(ctx, http.MethodGet, "/api/runs", nil)
	if err != nil {
		return nil, err
	}
	var all []failedRun
	if err = json.Unmarshal(body, &all); err != nil {
		return nil, fmt.Errorf("reading the runs: %w", err)
	}
	var runs []failedRun
	for _, r := range all {
		if (r.State == runFailed || r.State == "stalled") && r.Error != "" && strings.HasSuffix(path, "/"+r.Namespace+"/"+r.Cluster) {
			runs = append(runs, r)
		}
	}
	return runs, nil
}

func printItems(out io.Writer, heading string, items []healthItem) {
	if len(items) > 0 {
		_, _ = fmt.Fprintln(out, "\n"+heading)
	}
	for _, a := range items {
		_, _ = fmt.Fprintf(out, "  %s  %s\n", a.Severity, a.What)
		if a.Message != "" {
			_, _ = fmt.Fprintf(out, "    %s\n", strings.ReplaceAll(a.Message, "\n", "\n    "))
		}
		if a.Command != "" {
			_, _ = fmt.Fprintf(out, "    run: %s\n", a.Command)
		}
	}
}

func printHealth(out io.Writer, name string, st standing, h *healthAnswer, runs []failedRun, runsErr error) {
	_, _ = fmt.Fprintf(out, "Health of %s: %s\n", name, st.Verdict)
	if h.Workload != "" {
		_, _ = fmt.Fprintln(out, h.Workload)
	}
	var faults, workloads []healthItem
	for _, a := range h.Attention {
		if a.Section == "pods" {
			workloads = append(workloads, a)
		} else {
			faults = append(faults, a)
		}
	}
	printItems(out, "Needs attention", faults)
	printItems(out, "Workloads", workloads)
	if runsErr != nil {
		_, _ = fmt.Fprintf(out, "\nThe runs could not be read: %v\n", runsErr)
	}
	if len(runs) > 0 {
		_, _ = fmt.Fprintln(out, "\nFailed runs")
	}
	for _, r := range runs {
		_, _ = fmt.Fprintf(out, "  %s (%s)\n    %s\n", r.What, r.State, r.Error)
	}
	var warnings []string
	for _, e := range h.Events.Items {
		if e.Type == "Warning" {
			warnings = append(warnings, fmt.Sprintf("  %s  %s %s: %s", e.Last.UTC().Format(time.TimeOnly), e.Reason, e.Object, e.Message))
		}
	}
	if len(warnings) > 0 {
		_, _ = fmt.Fprintln(out, "\nWarnings, last hour")
		_, _ = fmt.Fprintln(out, strings.Join(warnings, "\n"))
	}
	if h.Events.Error != "" {
		_, _ = fmt.Fprintf(out, "\nThe events could not be read: %s\n", h.Events.Error)
	}
}
