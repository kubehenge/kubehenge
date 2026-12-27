package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"
)

func targetKeyPath(target string) string {
	return "/api/backup-targets/" + url.PathEscape(target) + "/key"
}

func (o *applianceOptions) targetKeyCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "target-key",
		Short: "Set or delete the key of a backup target",
		Long: `Set or delete the key of a backup target. Etcd snapshots and the management cluster's etcd backups
take it where they have none of their own, and so do clusters that record backups.sharedCredential.`,
	}
	var files []string
	set := &cobra.Command{
		Use:     "set TARGET --from-file KEY=FILE",
		Short:   "Set or replace a backup target's key",
		Example: `  kubehenge appliance target-key set minio --from-file accessKeyID=id.txt --from-file secretAccessKey=-`,
		Args:    argsSay(cobra.ExactArgs(1), "give the backup target's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			values, err := credentialValues(cmd.InOrStdin(), "backup", files)
			if err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				raw, err := s.call(ctx, http.MethodPut, targetKeyPath(args[0]), map[string]any{valuesField: values}, nil)
				if err != nil {
					return err
				}
				if bytes.Contains(raw, []byte(`"refused":true`)) {
					return say(cmd, "Saved. The store refused this key")
				}
				return say(cmd, fmt.Sprintf("The key of %s is set", args[0]))
			})
		},
	}
	set.Flags().StringArrayVar(&files, "from-file", nil, "a value as KEY=FILE, with - for standard input, repeated for both values")
	remove := &cobra.Command{
		Use:   "delete TARGET",
		Short: "Delete a backup target's key",
		Args:  argsSay(cobra.ExactArgs(1), "give the backup target's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodDelete, targetKeyPath(args[0]), nil, nil); err != nil {
					return err
				}
				return say(cmd, fmt.Sprintf("The key of %s is deleted", args[0]))
			})
		},
	}
	cmd.AddCommand(set, remove)
	return cmd
}
