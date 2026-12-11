package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/spf13/cobra"
)

// deployKeyWait is how long rotate-key waits for the forge to take the new key, unless --timeout says otherwise.
const (
	deployKeyWait = time.Hour
	keyAccepted   = "accepted"
)

// deployKeyAnswer is what the interface says of a cluster's deploy key.
type deployKeyAnswer struct {
	DeployKey            string `json:"deployKey"`
	DeployKeyFingerprint string `json:"deployKeyFingerprint"`
	State                string `json:"state"`
	Problem              string `json:"problem"`
}

func (o *clusterOptions) gitopsCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "gitops", Short: "Manage a cluster's GitOps deploy key"}
	cmd.AddCommand(o.rotateKeyCommand())
	return cmd
}

func (o *clusterOptions) rotateKeyCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rotate-key NAME",
		Short: "Replace a cluster's GitOps deploy key and wait for the repository to take the new one",
		Long: `Replace the deploy key the cluster reads its repository with. The command prints the new public key
to add to the repository's forge, then waits until the repository's host lets the key sign in. The
cluster cannot read the repository between the replacement and the moment the forge holds the new
key, so add it, then remove the old one. Changing the key needs Sys.Modify on the cluster's pool.
Ctrl+C or --no-wait stops waiting, and the new key stays.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			raw, err := o.call(cmd.Context(), http.MethodPost, path+"/gitops/rotate-key", nil)
			if err != nil {
				return err
			}
			var key deployKeyAnswer
			if err := json.Unmarshal(raw, &key); err != nil {
				return fmt.Errorf("the interface's answer: %w", err)
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "cluster %s: new deploy key %s, to add to the repository:\n%s\n", args[0], key.DeployKeyFingerprint, key.DeployKey)
			if o.noWait || key.State == keyAccepted {
				return nil
			}
			if err := o.untilKeyAccepted(cmd.Context(), cmd.ErrOrStderr(), path); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(out, "cluster %s: the repository takes the new deploy key\n", args[0])
			return nil
		},
	}
	o.namespaceFlag(cmd.Flags())
	o.waitFlags(cmd.Flags(), deployKeyWait)
	return cmd
}

// untilKeyAccepted asks the interface until the repository's host takes the cluster's deploy key,
// saying on out each time the state changes.
func (o *clusterOptions) untilKeyAccepted(ctx context.Context, out io.Writer, path string) error {
	var shown string
	return follow(ctx, cmp.Or(o.timeout, deployKeyWait), "waiting for the forge", "the interface", func(ctx context.Context) (bool, error) {
		raw, err := o.call(ctx, http.MethodGet, path+"/gitops/key", nil)
		if err != nil {
			return false, err
		}
		var key deployKeyAnswer
		if err := json.Unmarshal(raw, &key); err != nil {
			return false, fmt.Errorf("the interface's answer: %w", err)
		}
		line := "deploy key: waiting for the forge"
		if key.State == "unknown" {
			line = "deploy key: could not ask the repository: " + key.Problem
		}
		if key.State != keyAccepted && line != shown {
			shown = line
			_, _ = fmt.Fprintln(out, line)
		}
		return key.State == keyAccepted, nil
	})
}
