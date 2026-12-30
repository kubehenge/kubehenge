package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

const (
	// maxExportFile bounds an export bundle read for an import, as the interface bounds it.
	maxExportFile = 64 << 20
	// privateFileMode is the mode of a file with a secret or a spec in it.
	privateFileMode os.FileMode = 0o600
	// passphraseField is the request field that carries the state passphrase.
	passphraseField = "passphrase"
	// confirmField is the request field that confirms a destructive action.
	confirmField = "confirm"
	// actionRestore is the name of a restore, in the API and in the CLI.
	actionRestore = "restore"
)

const exportPassphraseUsage = "file holding the passphrase the export is encrypted with, else KUBEHENGE_EXPORT_PASSPHRASE holds it"

func (o *applianceOptions) snapshotKeyCommand() *cobra.Command {
	var out, passphraseFile string
	cmd := &cobra.Command{
		Use:   "key",
		Short: "Save the key that opens the etcd snapshots without this appliance",
		Long: `Save the age identities that open the management cluster's etcd snapshots, in the target and on the backup
volume, should the appliance and its exports be lost. Save it again after changing the target. A passphrase the appliance requires comes from --passphrase-file or
KUBEHENGE_PASSPHRASE.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			passphrase, err := secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE")
			if err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				key, err := s.call(ctx, http.MethodPost, "/api/appliance/etcd-backups/key", map[string]string{passphraseField: passphrase}, nil)
				if err != nil {
					return err
				}
				if err := os.WriteFile(out, key, privateFileMode); err != nil {
					return fmt.Errorf("saving the snapshot key: %w", err)
				}
				return say(cmd, "Saved to "+out)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&out, "file", "f", "kubehenge-snapshot-key.txt", "where to save the key")
	f.StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	return cmd
}

func (o *applianceOptions) exportCommand() *cobra.Command {
	var out, passphraseFile, exportFile string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Save the appliance's state, encrypted, for a new appliance to restore the management cluster",
		Long: `Save what a new appliance needs to restore the management cluster: the admin talosconfig, the state, the
settings and the target's access key, or the backup volume's keys when there is no target. The file is encrypted with the
export passphrase. Without one of your own, it makes one and prints it last, on standard error: keep it. A passphrase the appliance requires comes from --passphrase-file or KUBEHENGE_PASSPHRASE.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			state, err := secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE")
			if err != nil {
				return err
			}
			export, err := secretFrom(exportFile, "KUBEHENGE_EXPORT_PASSPHRASE")
			if err != nil {
				return err
			}
			var generated string
			if exportFile == "" && export == "" {
				generated = rand.Text()
				export = generated
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				bundle, err := s.call(ctx, http.MethodPost, "/api/appliance/export", map[string]string{passphraseField: state, "exportPassphrase": export}, nil)
				if err != nil {
					return err
				}
				if err := os.WriteFile(out, bundle, privateFileMode); err != nil {
					return fmt.Errorf("saving the export: %w", err)
				}
				if err := say(cmd, "Exported to "+out); err != nil || generated == "" {
					return err
				}
				// Last, and on standard error, so that redirected output does not keep it.
				if _, werr := fmt.Fprintln(cmd.ErrOrStderr(), "Export passphrase, keep it, the file opens only with it: "+generated); werr != nil {
					return fmt.Errorf("printing the export passphrase: %w", werr)
				}
				return nil
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&out, "file", "f", "kubehenge-export.age", "where to save the export")
	f.StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	f.StringVar(&exportFile, "export-passphrase-file", "", exportPassphraseUsage)
	return cmd
}

func (o *applianceOptions) importCommand() *cobra.Command {
	var exportFile string
	cmd := &cobra.Command{
		Use:   "import FILE",
		Short: "Restore the appliance's state from an export, in a new appliance",
		Long: `Restore the appliance's state from an export of "kubehenge appliance export", in a new appliance.
Then restore the management cluster from an etcd snapshot, or from the backup volume when there is no
target, and apply the settings once.`,
		Args: argsSay(cobra.ExactArgs(1), "give the export file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			export, err := secretFrom(exportFile, "KUBEHENGE_EXPORT_PASSPHRASE")
			if err != nil {
				return err
			}
			info, err := os.Stat(args[0])
			if err != nil || info.Size() > maxExportFile {
				return errors.New("the export file is missing or over 64 MiB")
			}
			bundle, err := os.ReadFile(filepath.Clean(args[0]))
			if err != nil {
				return fmt.Errorf("reading the export: %w", err)
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				req := map[string]any{"bundle": bundle, "exportPassphrase": export}
				var res struct {
					SpecWarning string `json:"specWarning"`
				}
				if _, err := s.call(ctx, http.MethodPost, "/api/appliance/import", req, &res); err != nil {
					return err
				}
				if res.SpecWarning != "" {
					if err := say(cmd, res.SpecWarning); err != nil {
						return err
					}
				}
				return say(cmd, "Imported. Restore a snapshot next.")
			})
		},
	}
	cmd.Flags().StringVar(&exportFile, "export-passphrase-file", "", exportPassphraseUsage)
	return cmd
}

func (o *applianceOptions) recreateCommand() *cobra.Command {
	return o.snapshotRunCommand(&snapshotRun{
		use:   "recreate SNAPSHOT",
		short: "Make the management cluster's VMs again and restore a snapshot into them",
		long: `Recreate the management cluster after its VMs were lost. It makes the VMs and configures the nodes,
restores the snapshot into them, then applies the management cluster whole. Clusters changed since the
snapshot go back to how they were then. A passphrase the appliance requires comes from --passphrase-file or
KUBEHENGE_PASSPHRASE.`,
		action: "recreate", started: "Recreating from ", done: "Recreated from ",
	})
}

func (o *applianceOptions) recoverCommand() *cobra.Command {
	return o.snapshotRunCommand(&snapshotRun{
		use:   "recover",
		short: "Make the management cluster again from the backup volume or the appliance's copy",
		long: `Recover the management cluster after its VMs were lost, from Kubehenge's own backups. It applies the
management cluster and waits for the backup volume. It then restores whichever is newer, the volume's
newest snapshot or the appliance's copy, and applies again. The log names the snapshot and where it was
read. A passphrase the appliance requires comes from --passphrase-file or KUBEHENGE_PASSPHRASE.`,
		action: "recover", started: "Recovering the management cluster", done: "Recovered the management cluster",
		own: true,
	})
}

// snapshotRun describes a command that starts a run of the appliance from one snapshot and follows
// it: restoring etcd, or recreating the management cluster. With own, the run picks the snapshot
// from the appliance's own backups and the command takes none.
type snapshotRun struct {
	use, short, long, action, started, done string
	own                                     bool
}

func (spec *snapshotRun) body(passphrase string, yes bool, nodes []string) map[string]any {
	body := map[string]any{passphraseField: passphrase}
	if spec.action == actionRestore {
		body[confirmField] = yes
	}
	if len(nodes) > 0 {
		body["nodes"] = nodes
	}
	return body
}

func (o *applianceOptions) snapshotRunCommand(spec *snapshotRun) *cobra.Command {
	wait, yes := true, false
	timeout := restoreWait
	var passphraseFile string
	var nodes []string
	takes := argsSay(cobra.ExactArgs(1), "give the snapshot's name")
	if spec.own {
		takes = argsSay(cobra.NoArgs, "recover takes no snapshot name")
	}
	cmd := &cobra.Command{
		Use:   spec.use,
		Short: spec.short,
		Long:  spec.long,
		Args:  takes,
		RunE: func(cmd *cobra.Command, args []string) error {
			passphrase, err := secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE")
			if err != nil {
				return err
			}
			path, name := "/api/appliance/etcd-backups/"+spec.action, ""
			if !spec.own {
				path = "/api/appliance/etcd-backups/snapshots/" + url.PathEscape(args[0]) + "/" + spec.action
				name = args[0]
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodPost, path, spec.body(passphrase, yes, nodes), nil); err != nil {
					return err
				}
				if !wait {
					return say(cmd, spec.started+name)
				}
				if err := s.untilJobEnds(ctx, cmd.ErrOrStderr(), timeout); err != nil {
					return err
				}
				return say(cmd, spec.done+name)
			})
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", true, "wait until the run ends, printing its log")
	cmd.Flags().DurationVar(&timeout, "timeout", restoreWait, "how long to wait before failing, while the run goes on in the appliance")
	cmd.Flags().StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	if spec.action == actionRestore {
		cmd.Flags().BoolVar(&yes, "yes", false, "restore although clusters are busy, which loses their changes since the snapshot")
	} else {
		cmd.Flags().StringSliceVar(&nodes, "nodes", nil, "the Proxmox VE nodes to make the VMs on, to replace one that left the cluster")
	}
	return cmd
}

func (o *applianceOptions) dismissWarningCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dismiss-warning",
		Short: "Silence the warning that the management cluster's etcd is not backed up, for 30 days",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				raw, err := s.call(ctx, http.MethodPost, "/api/appliance/etcd-backups/warning/dismissal", nil, nil)
				if err != nil {
					return err
				}
				return o.printBackupsAnswer(cmd, raw)
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}
