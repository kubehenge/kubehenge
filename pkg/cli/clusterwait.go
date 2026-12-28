package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// How long a command waits for the cluster to reach what it asked, unless --timeout says otherwise.
const (
	createWait  = time.Hour
	upgradeWait = time.Hour
	changeWait  = 30 * time.Minute
	deleteWait  = 30 * time.Minute
)

// goalKind is what a cluster is waited on to become.
type goalKind int

const (
	goalReady goalKind = iota
	goalUpgraded
	goalDeleted
)

// clusterGoal is what a command waits for and how long it waits by default. what names it in messages.
type clusterGoal struct {
	what    string
	timeout time.Duration
	kind    goalKind
}

var (
	goalCreated  = clusterGoal{"the creation", createWait, goalReady}
	goalChanged  = clusterGoal{"the change", changeWait, goalReady}
	goalUpgrade  = clusterGoal{"the upgrade", upgradeWait, goalUpgraded}
	goalDeletion = clusterGoal{"the deletion", deleteWait, goalDeleted}
	goalRollout  = clusterGoal{"the rollout", time.Hour, goalReady}
)

// waitFlags adds the flags of a command that waits for the cluster to reach what it asked.
func (o *clusterOptions) waitFlags(f *pflag.FlagSet, def time.Duration) {
	f.BoolVar(&o.noWait, "no-wait", false, "ask for it and return, without waiting for the cluster to get there")
	o.timeoutFlag(f, def)
}

// timeoutFlag is --timeout, which stays unset in o so that each command gives its own default.
func (o *clusterOptions) timeoutFlag(f *pflag.FlagSet, def time.Duration) {
	f.DurationVar(&o.timeout, "timeout", 0, fmt.Sprintf("how long to wait before stopping, while it goes on in the controller (default %s)", def))
}

// changeFlags adds --dry-run and the wait flags to a command that changes a cluster.
func (o *clusterOptions) changeFlags(f *pflag.FlagSet) {
	o.dryRunFlag(f)
	o.waitFlags(f, changeWait)
}

// await follows the cluster at path until it has reached the goal, one line per status on standard
// error. It fails with the reason when the interface shows the cluster as failed. A cluster that
// reads as reached on two polls in a row is, since a change just made may not have shown yet.
func (o *clusterOptions) await(ctx context.Context, name, path string, goal clusterGoal) error {
	if o.noWait {
		return nil
	}
	var shown, trouble string
	reached, ended := false, false
	poll := func(ctx context.Context) (bool, error) {
		c, err := o.clusterNow(ctx, path, goal.kind)
		if err != nil {
			return false, err
		}
		if c == nil {
			if goal.kind != goalDeleted {
				return true, fmt.Errorf("cluster %s not found", name)
			}
			_, _ = fmt.Fprintf(o.errOut, "cluster %s: gone\n", name)
			return true, nil
		}
		if why := c.failure(); why != "" {
			return true, fmt.Errorf("cluster %s: %s", name, why)
		}
		o.sayOnChange(&trouble, name, c.retrying())
		o.sayOnChange(&shown, name, c.status())
		if goal.kind == goalDeleted {
			return false, nil
		}
		if c.Deleting {
			return true, fmt.Errorf("cluster %s is being deleted", name)
		}
		held := reached && c.reached(goal.kind)
		reached = c.reached(goal.kind)
		return held, nil
	}
	err := follow(ctx, cmp.Or(o.timeout, goal.timeout), goal.what, "the controller", func(ctx context.Context) (bool, error) {
		done, err := poll(ctx)
		ended = done
		return done, err
	})
	if err != nil && !ended && trouble != "" {
		return fmt.Errorf("%w. Last error seen: %s", err, trouble)
	}
	return err
}

// sayOnChange prints line on standard error unless it is empty or what last holds, and keeps it.
func (o *clusterOptions) sayOnChange(last *string, name, line string) {
	if line != "" && line != *last {
		*last = line
		_, _ = fmt.Fprintf(o.errOut, "cluster %s: %s\n", name, line)
	}
}

// clusterNow reads the cluster at path as the interface shows it, nil once it is gone or not found.
func (o *clusterOptions) clusterNow(ctx context.Context, path string, kind goalKind) (*listedCluster, error) {
	if kind != goalDeleted {
		body, err := o.call(ctx, http.MethodGet, path, nil)
		if _, absent := errors.AsType[*notFoundError](err); absent {
			return nil, nil //nolint:nilnil // a cluster that is not found is the answer, not an error.
		}
		if err != nil {
			return nil, err
		}
		var c listedCluster
		if err = json.Unmarshal(body, &c); err != nil {
			return nil, fmt.Errorf("reading the cluster: %w", err)
		}
		return &c, nil
	}
	body, err := o.call(ctx, http.MethodGet, "/api/clusters", nil)
	if err != nil {
		return nil, err
	}
	var all []listedCluster
	if err = json.Unmarshal(body, &all); err != nil {
		return nil, fmt.Errorf("reading the clusters: %w", err)
	}
	for i := range all {
		if clusterAPIPath(all[i].Namespace, all[i].Name) == path {
			return &all[i], nil
		}
	}
	return nil, nil //nolint:nilnil // a cluster that is gone is the answer, not an error.
}

func clusterAPIPath(namespace, name string) string {
	return "/api/clusters/" + url.PathEscape(namespace) + "/" + url.PathEscape(name)
}

// failure is why the interface shows the cluster as failed for good, or "".
func (c *listedCluster) failure() string {
	if c.Phase == "Failed" {
		reason := "no reason given"
		for _, l := range c.Conditions {
			if l.Status == "False" && l.Message != "" {
				reason = l.Message
				break
			}
		}
		return "failed: " + reason
	}
	if c.Talos != nil && c.Talos.Failed != "" {
		return "the Talos upgrade failed on " + c.Talos.Failed
	}
	return ""
}

// retrying is what the interface shows as wrong that may still mend: a deletion of a paused
// cluster, a machine that a health check replaces, or the last reconcile error, which the
// controller keeps until a reconcile succeeds.
func (c *listedCluster) retrying() string {
	if why := c.pausedDeletion(); why != "" {
		return why
	}
	for _, m := range c.Machines {
		if m.Phase == "Failed" {
			return fmt.Sprintf("machine %s failed: %s", m.Name, cmp.Or(m.Waiting, "no reason given"))
		}
	}
	if c.ControllerError != "" {
		return "the controller reports an error: " + c.ControllerError
	}
	return ""
}

// reached tells whether the cluster is steady: available, nothing rolling out, every machine ready
// and, for goalUpgraded, running the version it is set to.
func (c *listedCluster) reached(kind goalKind) bool {
	if !c.Available || c.upgrading() || (c.Running != "" && c.Running != c.Version) {
		return false
	}
	if slices.ContainsFunc(c.Conditions, func(l listedCondition) bool { return l.Type == "TopologyReconciled" && l.Status != conditionTrue }) {
		return false
	}
	if !c.ControlPlane.steady() || !c.Workers.steady() {
		return false
	}
	for _, m := range c.Machines {
		if !m.Ready || (kind == goalUpgraded && m.Version != c.Version) {
			return false
		}
	}
	return true
}

// steady is the interface's own test of a set of machines that has nothing left to roll out.
func (r replicas) steady() bool {
	return r.Ready == r.Desired && r.Available == r.Desired && r.UpToDate == r.Desired
}

// waitCommand waits for a change made elsewhere, such as by GitOps.
func (o *clusterOptions) waitCommand() *cobra.Command {
	var forWhat string
	cmd := &cobra.Command{
		Use:   "wait NAME --for ready|upgraded|deleted",
		Short: "Wait until a cluster is ready, runs its version on every machine, or is gone",
		Long: `Wait until a cluster is what --for says, for a script that started the change elsewhere, such as
GitOps. It reads what the interface shows: ready is available with nothing left to roll out, upgraded
is ready with every machine running the cluster's version, and deleted is gone.

It prints one line on standard error per status, exits 0 once the cluster is there, and else
non-zero with the reason: the interface shows the cluster as failed, or --timeout passed. The timeout
is an hour, or 30 minutes for deleted.`,
		Example: "  kubehenge cluster wait web --for ready --timeout 20m",
		Args:    argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			goal, ok := map[string]clusterGoal{"ready": goalRollout, "upgraded": goalUpgrade, "deleted": goalDeletion}[forWhat]
			if !ok {
				return errors.New("--for is required: ready, upgraded or deleted")
			}
			path, err := o.clusterPath(cmd.Context(), args[0])
			if _, gone := errors.AsType[*noClusterError](err); gone && goal.kind == goalDeleted {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "cluster %s: gone\n", args[0])
				return nil
			}
			if err != nil {
				return err
			}
			if err = o.await(cmd.Context(), args[0], path, goal); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "cluster %s is %s\n", args[0], forWhat)
			return writeErr(err)
		},
	}
	cmd.Flags().StringVar(&forWhat, "for", "", "what to wait for: ready, upgraded or deleted")
	o.timeoutFlag(cmd.Flags(), goalRollout.timeout)
	o.namespaceFlag(cmd.Flags())
	return cmd
}
