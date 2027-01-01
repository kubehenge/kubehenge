package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/spf13/pflag"
)

type plannedChange struct {
	Setting string `json:"setting"`
	Effect  string `json:"effect"`
}

type planAnswer struct {
	Changes  []plannedChange `json:"changes"`
	Warnings []string        `json:"warnings"`
}

const (
	noneName         = "none"
	controlPlaneName = "control-plane"
	workersName      = "workers"
)

var effectWords = map[string]string{
	noneName:         "replaces no machine",
	"scales":         "adds or removes machines",
	controlPlaneName: "replaces the control plane, one machine at a time",
	workersName:      "replaces the workers, one machine at a time",
	"all":            "replaces every machine, one at a time",
}

func (o *clusterOptions) dryRunFlag(f *pflag.FlagSet) {
	f.BoolVar(&o.dryRun, "dry-run", false, "print the plan the interface shows for the change, its steps and warnings, and change nothing")
}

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
