package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	cmd := &cobra.Command{Use: "gitops", Short: "Manage a cluster's GitOps keys"}
	cmd.AddCommand(o.rotateKeyCommand(), o.trustHostKeyCommand())
	return cmd
}

func (o *clusterOptions) rotateKeyCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rotate-key NAME",
		Short: "Make a new GitOps deploy key and wait for the repository to take it",
		Long: `Make a new deploy key for the cluster. The command prints its public key to add to the repository's
forge, then waits until the repository's host lets it sign in. The cluster keeps reading with the old
key until then, and the controller switches to the new one. Remove the old key from the forge
afterwards. Changing the key needs Sys.Modify on the cluster's pool. Ctrl+C or --no-wait stops
waiting, and the new key stays pending.`,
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
			_, _ = fmt.Fprintf(out, "cluster %s: pending deploy key %s, to add to the repository:\n%s\n", args[0], key.DeployKeyFingerprint, key.DeployKey)
			if o.noWait || key.State == keyAccepted {
				return nil
			}
			if err := o.untilKeyAccepted(cmd.Context(), cmd.ErrOrStderr(), path); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(out, "cluster %s: the repository takes the new deploy key, and the cluster switches to it\n", args[0])
			return nil
		},
	}
	o.namespaceFlag(cmd.Flags())
	o.waitFlags(cmd.Flags(), deployKeyWait)
	return cmd
}

// hostKeyAnswer is what the interface says of a cluster's repository host.
type hostKeyAnswer struct {
	GitOps hostKeys `json:"gitops"`
}

type hostKeys struct {
	HostKeys    []string `json:"hostKeys"`
	NewHostKeys []string `json:"newHostKeys"`
}

func (o *clusterOptions) trustHostKeyCommand() *cobra.Command {
	var fingerprints []string
	cmd := &cobra.Command{
		Use:   "trust-host-key NAME",
		Short: "Trust the new SSH keys of a cluster's repository host",
		Long: `Take the keys the repository's host presents now in place of the trusted ones. The command shows
both and asks, or takes the fingerprints compared with the host's own, one --fingerprint for each
changed key. It needs Sys.Modify on the cluster's pool.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.trustHostKey(cmd, args[0], fingerprints)
		},
	}
	o.namespaceFlag(cmd.Flags())
	cmd.Flags().StringArrayVar(&fingerprints, "fingerprint", nil, "a new key's SHA256 fingerprint to trust, repeatable")
	return cmd
}

func (o *clusterOptions) trustHostKey(cmd *cobra.Command, name string, fingerprints []string) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	offered, err := o.showHostKeys(ctx, out, path)
	if err != nil {
		return err
	}
	if len(offered) == 0 {
		return errors.New("the repository's host offers no new key")
	}
	if len(fingerprints) == 0 {
		if !confirmedWith(cmd.InOrStdin(), cmd.ErrOrStderr(), "Trust the new keys? [y/N] ") {
			return errors.New("keys not trusted: answer y, or name them with --fingerprint")
		}
		fingerprints = offered
	}
	if _, err := o.call(ctx, http.MethodPost, path+"/gitops/trust-host-key", map[string][]string{"fingerprints": fingerprints}); err != nil {
		if _, shown := o.showHostKeys(ctx, out, path); shown != nil {
			return errors.Join(err, shown)
		}
		return err
	}
	_, _ = fmt.Fprintf(out, "cluster %s: new host keys trusted\n", name)
	return nil
}

// showHostKeys prints the trusted and the new keys of the cluster's repository host, and returns
// the new ones.
func (o *clusterOptions) showHostKeys(ctx context.Context, out io.Writer, path string) ([]string, error) {
	raw, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var c hostKeyAnswer
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("the interface's answer: %w", err)
	}
	for _, k := range c.GitOps.HostKeys {
		_, _ = fmt.Fprintln(out, "trusted:", k)
	}
	for _, k := range c.GitOps.NewHostKeys {
		_, _ = fmt.Fprintln(out, "new:", k)
	}
	return c.GitOps.NewHostKeys, nil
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
