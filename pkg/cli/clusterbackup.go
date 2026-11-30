package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

// backupCommand is the interface's Back up now.
func (o *clusterOptions) backupCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup NAME",
		Short: "Back up a cluster now",
		Long: `Back up a cluster now, as the interface's Back up now does: a backup of what the cluster's
backup schedule backs up, which Velero makes in the background. Backups must be set up for the cluster.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if err = o.available(cmd.Context(), path, "backUp"); err != nil {
				return err
			}
			body, err := o.call(cmd.Context(), http.MethodPost, path+"/backups", nil)
			if err != nil {
				return err
			}
			var made struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(body, &made) // a description that does not read only costs the name
			if made.Name == "" {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "backup of %s started\n", args[0])
				return nil
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "backup %s of %s started\n", made.Name, args[0])
			return nil
		},
	}
	o.namespaceFlag(cmd.Flags())
	return cmd
}

// restoreCommand is the interface's Restore on the Backups view.
func (o *clusterOptions) restoreCommand() *cobra.Command {
	var backup string
	var namespaces, skipNamespaces, kinds, skipKinds []string
	var withoutVolumes bool
	cmd := &cobra.Command{
		Use:   "restore NAME --backup BACKUP",
		Short: "Bring back a finished backup into a cluster",
		Long: `Bring back a finished backup into the cluster, as the interface's Restore does. It brings back
everything in the backup unless --namespaces, --kinds or their --skip forms narrow it. "backups list"
shows the backups to choose from. What the cluster still has is kept as it is: to replace a namespace, delete it first.`,
		Example: `  kubehenge cluster restore web --backup kubehenge-x7k2p
  kubehenge cluster restore web --backup kubehenge-x7k2p --namespaces shop --without-volumes`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if backup == "" {
				return errors.New("name the backup to restore with --backup")
			}
			req := map[string]any{"backup": backup}
			for key, list := range map[string][]string{"namespaces": namespaces, "excludedNamespaces": skipNamespaces, "resources": kinds, "excludedResources": skipKinds} {
				if len(list) > 0 {
					req[key] = list
				}
			}
			if withoutVolumes {
				req["volumeData"] = false
			}
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if err = o.available(cmd.Context(), path, "restore"); err != nil {
				return err
			}
			if _, err = o.call(cmd.Context(), http.MethodPost, path+"/restores", req); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "restore of %s into %s started\n", backup, args[0])
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&backup, "backup", "", "the finished backup to bring back")
	f.StringSliceVar(&namespaces, "namespaces", nil, "bring back only these namespaces")
	f.StringSliceVar(&skipNamespaces, "skip-namespaces", nil, "leave these namespaces out")
	f.StringSliceVar(&kinds, "kinds", nil, "bring back only these kinds, by plural name such as deployments")
	f.StringSliceVar(&skipKinds, "skip-kinds", nil, "leave these kinds out")
	f.BoolVar(&withoutVolumes, "without-volumes", false, "leave the volumes' data out")
	o.namespaceFlag(f)
	return cmd
}
