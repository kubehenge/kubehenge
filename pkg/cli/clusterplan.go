package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/spf13/pflag"
)

// plannedChange is one setting a change sets anew and what that does to the cluster's machines, as the
// interface's plan answers it.
type plannedChange struct {
	Setting string `json:"setting"`
	Effect  string `json:"effect"`
}

// planAnswer is the part of the interface's plan the commands print: its steps and warnings.
type planAnswer struct {
	Changes  []plannedChange `json:"changes"`
	Warnings []string        `json:"warnings"`
}

// Names the API uses for what a change replaces and for a machine's role.
const (
	noneName         = "none"
	controlPlaneName = "control-plane"
	workersName      = "workers"
)

// effectWords say what a planned change does to the machines, by the interface's effect names.
var effectWords = map[string]string{
	noneName:         "replaces no machine",
	"scales":         "adds or removes machines",
	controlPlaneName: "replaces the control plane, one machine at a time",
	workersName:      "replaces the workers, one machine at a time",
	"all":            "replaces every machine, one at a time",
}

// dryRunFlag adds --dry-run to a command that changes a cluster.
func (o *clusterOptions) dryRunFlag(f *pflag.FlagSet) {
	f.BoolVar(&o.dryRun, "dry-run", false, "print the plan the interface shows for the change, its steps and warnings, and change nothing")
}

// plan asks the interface what a change would do, without making it.
func (o *clusterOptions) plan(ctx context.Context, path string, req map[string]any) (*planAnswer, error) {
	body, err := o.call(ctx, http.MethodPost, path+"/plan", req)
	if err != nil {
		return nil, err
	}
	var plan planAnswer
	if err := json.Unmarshal(body, &plan); err != nil {
		return nil, fmt.Errorf("reading the plan: %w", err)
	}
	return &plan, nil
}

// showPlan prints the plan of a change as the interface shows it, and changes nothing.
func (o *clusterOptions) showPlan(ctx context.Context, out io.Writer, path, name string, req map[string]any) error {
	plan, err := o.plan(ctx, path, req)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Plan for cluster %s, nothing is changed:\n", name)
	if len(plan.Changes) == 0 {
		_, _ = fmt.Fprintln(out, "  no setting differs from what the cluster has")
	}
	for _, c := range plan.Changes {
		words := effectWords[c.Effect]
		if words == "" {
			words = c.Effect
		}
		_, _ = fmt.Fprintf(out, "  %s: %s\n", c.Setting, words)
	}
	for _, w := range plan.Warnings {
		_, _ = fmt.Fprintf(out, "warning: %s\n", w)
	}
	return nil
}
