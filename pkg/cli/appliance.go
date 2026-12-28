package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	// mib is the bytes of a MiB, the unit sizes are shown in.
	mib = 1 << 20
	// appliancePoll is how often a command that waits asks again.
	appliancePoll = 2 * time.Second
	// pollTries and pollRetryPause bound how a failed poll is asked again.
	pollTries      = 3
	pollRetryPause = 500 * time.Millisecond
	// pollOutage is how long a wait on a run rides out failed polls before it gives up.
	pollOutage = 5 * time.Minute
	// snapshotWait and restoreWait bound how long take and restore wait for the result.
	snapshotWait = 15 * time.Minute
	restoreWait  = time.Hour
	// applianceUpgradeWait bounds how long upgrade waits for the result, restart included. The
	// updater ends a stalled download itself, and a slow one may take hours.
	applianceUpgradeWait = 24 * time.Hour
	// tabWidth and columnGap lay the tables out as kubectl's are.
	tabWidth  = 4
	columnGap = 2
)

// applianceOptions are the flags of the appliance commands, which sign in to the appliance's
// interface and ask it what its pages ask, so that its checks and refusals hold for both.
type applianceOptions struct {
	check appliance.ServiceCheck
	// output is --output: json or yaml for what the interface answers, empty for the table.
	output string
	// quiet is health's --quiet.
	quiet bool
}

// applianceSession is the client the commands reach the interface with, as the login's user.
type applianceSession = interfaceClient

// errSkipPrint ends a command whose answer was printed as JSON.
var errSkipPrint = errors.New("printed")

func newApplianceCommand() *cobra.Command {
	o := &applianceOptions{check: appliance.ServiceCheck{Wait: healthWait, Settle: healthSettle}}
	cmd := &cobra.Command{
		Use:   "appliance",
		Short: "Look after the appliance from its shell, as its Administration pages do",
		Long: `Look after the appliance from its shell, as its Administration pages do.

Run it in the appliance. Every command except health reaches the interface as the user
"kubehenge login" signed in. The user's privileges and the interface's checks apply as on its pages.

Sign in first, in the appliance with
"kubehenge login https://127.0.0.1 --user root@pam --password-file FILE".`,
	}
	cmd.AddCommand(o.healthCommand(), o.upgradesCommand(), o.upgradeCommand(), o.etcdBackupsCommand(), o.specKeyCommand(), o.notificationsCommand(),
		o.activityCommand(), o.targetKeyCommand(), o.takeOverCommand(), o.reconnectCommand(), o.cancelCommand(), o.readyForRebootCommand(), o.exportCommand(), o.importCommand(),
		o.settingsCommand(), o.statusCommand(), o.certificateCommand(), o.statePassphraseCommand(), o.managementUpgradesCommand())
	return cmd
}

// errNotReadyForReboot ends ready-for-reboot with a blocker, so that the exit status is not 0.
var errNotReadyForReboot = errors.New("not ready for a node reboot")

func (o *applianceOptions) readyForRebootCommand() *cobra.Command {
	var node string
	cmd := &cobra.Command{
		Use:   "ready-for-reboot",
		Short: "Exit 0 only when a Proxmox VE node may be rebooted",
		Long: `Exit 0 only when every etcd member of the management cluster and of every workload cluster is
healthy. It lists each Proxmox VE node and what it waits for, and the exit status is 1 while any must
wait. With --node, only that node's guests must be able to go away without costing any etcd its quorum.

Patch the nodes one at a time. Run it, reboot one node, wait for it to pass again, then do the next.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				path := "/api/appliance/reboot-ready"
				if node != "" {
					path += "?node=" + url.QueryEscape(node)
				}
				var v struct {
					Answer provisioner.RebootAnswer   `json:"answer"`
					Nodes  []provisioner.RebootAnswer `json:"nodes"`
				}
				if _, err := s.call(ctx, http.MethodGet, path, nil, &v); err != nil {
					return err
				}
				if node != "" {
					if !v.Answer.Ready {
						return fmt.Errorf("%w: %s", errNotReadyForReboot, v.Answer.Blocker)
					}
					return say(cmd, "Ready to reboot "+node)
				}
				return printRebootNodes(cmd, v.Nodes, v.Answer)
			})
		},
	}
	cmd.Flags().StringVar(&node, "node", "", "Proxmox VE node to be rebooted")
	return cmd
}

// printRebootNodes lists each node and what it waits for, and fails while any node, or the clusters'
// etcd, must wait.
func printRebootNodes(cmd *cobra.Command, nodes []provisioner.RebootAnswer, fleet provisioner.RebootAnswer) error {
	var waiting []string
	if len(nodes) > 0 {
		t := table(cmd)
		row(t, "NODE", "STATE", "DETAIL")
		for _, n := range nodes {
			state, detail := "Ready", n.Note
			if !n.Ready {
				state, detail = "Wait", n.Blocker
				if n.Unknown {
					// Nothing is known of a node that does not answer, which the interface says too.
					state = "Unknown"
				}
				waiting = append(waiting, n.Node)
			}
			row(t, n.Node, state, cmp.Or(detail, "-"))
		}
		if err := flush(t); err != nil {
			return err
		}
	}
	switch {
	case !fleet.Ready:
		return fmt.Errorf("%w: %s", errNotReadyForReboot, fleet.Blocker)
	case len(waiting) > 0:
		return fmt.Errorf("%w: %s must wait", errNotReadyForReboot, joinList(waiting, "and"))
	case len(nodes) == 0:
		return say(cmd, "Ready for a node reboot")
	}
	return nil
}

// outputFlag adds --output to a command that prints what the interface answers.
func (o *applianceOptions) outputFlag(cmd *cobra.Command) {
	outputFlag(cmd.Flags(), &o.output, "print the interface's answer as json or yaml")
}

func (o *applianceOptions) healthCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "health",
		Short: "Check that the interface answers and stays up, as after an upgrade",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.runHealth(cmd)
		},
	}
	cmd.Flags().BoolVar(&o.quiet, "quiet", false, "print nothing, for scripts: the exit status is the answer")
	outputFlag(cmd.Flags(), &o.output, "print the verdict as json or yaml")
	cmd.Flags().StringVar(&o.check.CertFile, "cert", appliance.InstallerCertificatePath, "certificate the interface must present")
	cmd.Flags().StringVar(&o.check.StoredFile, "stored-cert", appliance.InterfaceCertificatePath, "certificate an administrator gave the interface, which it must present instead while the file reads cleanly")
	cmd.Flags().StringVar(&o.check.Address, "address", "127.0.0.1:443", "where the interface listens")
	cmd.Flags().DurationVar(&o.check.Wait, "wait", healthWait, "how long the interface has to answer")
	cmd.Flags().DurationVar(&o.check.Settle, "settle", healthSettle, "how long the interface must stay up after it answers")
	return cmd
}

// managementUpgrade is the part of the upgrades reply that says why the management cluster's own
// upgrade failed.
type managementUpgrade struct {
	Failed string `json:"failed"`
}

func (o *applianceOptions) upgradesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upgrades",
		Short: "Show the installed release, the newer ones and how the last upgrade went",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v struct {
					Appliance  bool                    `json:"appliance"`
					Version    string                  `json:"version"`
					Available  []string                `json:"available"`
					Error      string                  `json:"error"`
					Warning    string                  `json:"warning"`
					Status     *appliance.UpdateStatus `json:"status"`
					Management *managementUpgrade      `json:"management"`
				}
				if err := o.get(ctx, cmd, s, "/api/appliance/upgrades", &v); err != nil {
					return err
				}
				if !v.Appliance {
					return errors.New("this is not the appliance, and Kubehenge upgrades itself only there")
				}
				t := table(cmd)
				row(t, "Installed", v.Version)
				row(t, "Available", orNone(strings.Join(v.Available, ", ")))
				if v.Error != "" {
					row(t, "Index", v.Error)
				}
				if v.Warning != "" {
					row(t, "Warning", v.Warning)
				}
				for _, line := range upgradeLines(v.Status) {
					row(t, line[0], line[1])
				}
				if v.Management != nil && v.Management.Failed != "" {
					row(t, "Management", v.Management.Failed)
				}
				return flush(t)
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}

// upgradeLines says how the updater's last upgrade went.
func upgradeLines(st *appliance.UpdateStatus) [][2]string {
	if st == nil {
		return nil
	}
	at := st.Time.UTC().Format(time.RFC3339)
	var last string
	switch {
	case st.RolledBack:
		last = fmt.Sprintf("to %s rolled back to %s, %s", st.To, st.From, at)
	case st.State == appliance.StateFailed:
		last = fmt.Sprintf("to %s failed, %s", orNone(st.To), at)
	case st.State == appliance.StateUpdating:
		last = "from " + st.From + " under way"
	default:
		last = fmt.Sprintf("%s from %s to %s, %s", st.State, st.From, orNone(st.To), at)
	}
	lines := [][2]string{{"Last upgrade", last}}
	if st.Error != "" {
		lines = append(lines, [2]string{"Reason", st.Error})
	}
	return lines
}

func (o *applianceOptions) upgradeCommand() *cobra.Command {
	var noWait bool
	timeout := applianceUpgradeWait
	cmd := &cobra.Command{
		Use:   "upgrade VERSION",
		Short: "Upgrade the appliance to a newer signed release",
		Long: `Upgrade the appliance to a newer signed release. The interface restarts on the new release.
If it does not come up, the updater puts the old release back. "kubehenge appliance upgrades" shows
how the upgrade went.

It waits until the upgrade ends, with one line on standard error per step, and rides out the
restart. It exits non-zero when the upgrade failed or was rolled back. An upgrade from a release that
signs everyone out ends a password login, so only one made with an API token sees that one's end.
--no-wait returns once it is asked for.`,
		Args: argsSay(cobra.ExactArgs(1), "give the version to upgrade to"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var before struct {
					Status *appliance.UpdateStatus `json:"status"`
				}
				if _, err := s.call(ctx, http.MethodGet, "/api/appliance/upgrades", nil, &before); err != nil {
					return err
				}
				if _, err := s.call(ctx, http.MethodPost, "/api/appliance/upgrades", map[string]string{"version": args[0]}, nil); err != nil {
					return err
				}
				if err := say(cmd, "Upgrading to "+args[0]); err != nil || noWait {
					return err
				}
				return s.untilUpgraded(ctx, cmd.ErrOrStderr(), before.Status, timeout)
			})
		},
	}
	waitFlags(cmd.Flags(), &noWait, &timeout, applianceUpgradeWait)
	return cmd
}

// untilUpgraded follows the updater's upgrade started after before until it ends, one line per step.
func (s *applianceSession) untilUpgraded(ctx context.Context, out io.Writer, before *appliance.UpdateStatus, timeout time.Duration) error {
	var step string
	say := func(now string) {
		if now != "" && now != step {
			step = now
			_, _ = fmt.Fprintf(out, "upgrade: %s\n", step)
		}
	}
	return follow(ctx, timeout, "the upgrade", "the appliance", func(ctx context.Context) (bool, error) {
		var v struct {
			Status *appliance.UpdateStatus `json:"status"`
		}
		if _, err := s.call(ctx, http.MethodGet, "/api/appliance/upgrades", nil, &v); err != nil {
			// An older release's upgrade ends every session, so a password login cannot see its end. That is no failure.
			if errors.Is(err, errLoginEnded) && !errors.As(err, new(tokenRefusedError)) {
				_, _ = fmt.Fprintln(out, "upgrade: the upgrade ended this sign-in. Run kubehenge login again, then kubehenge appliance upgrades")
				return true, nil
			}
			// The interface refuses sessions while it upgrades, and tells anyone how far it is.
			var now struct {
				State string `json:"state"`
				Step  string `json:"step"`
			}
			if _, stateErr := s.call(ctx, http.MethodGet, "/api/upgrade", nil, &now); stateErr != nil || now.State != appliance.StateUpdating {
				return false, err
			}
			say(cmp.Or(now.Step, "waiting for the updater"))
			return false, nil
		}
		st := v.Status
		// A status that is not newer than the one from before the request is an older upgrade's.
		if st == nil || (before != nil && !st.Time.After(before.Time)) {
			return false, nil
		}
		say(st.Step)
		switch st.State {
		case appliance.StateUpdating:
			return false, nil
		case appliance.StateSucceeded:
			return true, nil
		}
		return true, upgradeFailure(st)
	})
}

// upgradeFailure says how an upgrade that did not succeed ended.
func upgradeFailure(st *appliance.UpdateStatus) error {
	how := fmt.Sprintf("the upgrade to %s ended as %s", orNone(st.To), st.State)
	switch {
	case st.RolledBack:
		how = fmt.Sprintf("the upgrade to %s failed and was rolled back to %s", orNone(st.To), st.From)
	case st.State == appliance.StateFailed:
		how = fmt.Sprintf("the upgrade to %s failed", orNone(st.To))
	}
	return fmt.Errorf("%s: %s", how, cmp.Or(st.Error, "no reason given"))
}

// waitFlags adds the flags of a command that waits for the appliance's run to end.
func waitFlags(f *pflag.FlagSet, noWait *bool, timeout *time.Duration, def time.Duration) {
	f.BoolVar(noWait, "no-wait", false, "ask for it and return, without waiting for the run to end")
	f.DurationVar(timeout, "timeout", def, "how long to wait before stopping, while the run goes on in the appliance")
}

func (o *applianceOptions) etcdBackupsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "etcd-backups",
		Short: "Show how the management cluster's etcd is backed up",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v appliance.EtcdBackupStatus
				if err := o.get(ctx, cmd, s, "/api/appliance/etcd-backups", &v); err != nil {
					return err
				}
				return printBackups(cmd, &v)
			})
		},
	}
	o.outputFlag(cmd)
	cmd.AddCommand(o.setUpBackupsCommand(), o.backupsOffCommand(), o.snapshotsCommand(), o.takeSnapshotCommand(), o.restoreEtcdCommand(),
		o.recreateCommand(), o.recoverCommand(), o.dismissWarningCommand(), o.snapshotKeyCommand())
	return cmd
}

func (o *applianceOptions) specKeyCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "spec-key", Short: "Manage the recovery key that opens the Secrets in stored cluster specs"}
	cmd.AddCommand(&cobra.Command{
		Use:   "rotate",
		Short: "Replace the recovery key and re-seal every stored spec to it and the extra recipients",
		Long: `Replace the recovery key and re-seal every stored spec to the new key and the extra recipients.
The old key is kept until every spec is re-sealed, so a run that stops halfway is finished by running
it again. Export the appliance's state afterwards: older exports carry the old key.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var res struct {
					UnreadableSpecs []string `json:"unreadableSpecs"`
				}
				if _, err := s.call(ctx, http.MethodPost, "/api/appliance/spec-key/rotation", nil, &res); err != nil {
					return err
				}
				if len(res.UnreadableSpecs) > 0 {
					if err := say(cmd, "No known key opens these stored specs, so they are left as they are: "+strings.Join(res.UnreadableSpecs, ", ")); err != nil {
						return err
					}
				}
				return say(cmd, "The recovery key is replaced and the stored specs are re-sealed. Export again: kubehenge appliance export")
			})
		},
	})
	return cmd
}

// printBackupPlaces writes where the backups are and what the backup volume holds.
func printBackupPlaces(t *tabwriter.Writer, v *appliance.EtcdBackupStatus) {
	if v.Where != nil {
		row(t, "Backups in", strings.Join(v.Where.Where, ", "))
		last := "none yet"
		if v.Where.Last != nil {
			last = v.Where.Last.UTC().Format(time.RFC3339)
		}
		row(t, "Last backup", last)
		if v.Where.Error != "" {
			row(t, "Failed", v.Where.Error)
		}
	}
	vol := v.Volume
	if vol == nil {
		return
	}
	if vol.Last != nil {
		row(t, "Volume snapshot", vol.Last.Name)
	}
	if vol.Export != nil {
		row(t, "Volume export", vol.Export.Name)
	}
	if vol.Copy != nil {
		row(t, "Appliance copy", fmt.Sprintf("%s, %d of %d MiB", cmp.Or(vol.Copy.Snapshot, "none"), vol.Copy.Bytes/mib, vol.Copy.Cap/mib))
	}
}

const exportDueWarning = "No export of the appliance's state since its settings changed. A new appliance cannot take over without one: kubehenge appliance export"

func printBackups(cmd *cobra.Command, v *appliance.EtcdBackupStatus) error {
	t := table(cmd)
	printBackupPlaces(t, v)
	if v.Where != nil && v.Where.SameHost {
		row(t, "Warning", appliance.SameHostWarning)
	}
	if v.Settings == nil && v.Volume != nil {
		if v.ExportDue {
			row(t, "Warning", exportDueWarning)
		}
		return flush(t)
	}
	if v.Settings == nil {
		row(t, "Backups", "Off")
		if v.Warning.Shown() {
			row(t, "Warning", "The management cluster's etcd is not backed up. Every cluster's CAs, kubeconfigs and backup keys live only there.")
		} else if v.Warning != nil && v.Warning.Dismissal != nil {
			d := v.Warning.Dismissal
			row(t, "Warning", fmt.Sprintf("Dismissed by %s on %s until %s", d.By, d.At.UTC().Format(time.DateOnly), d.Until.UTC().Format(time.DateOnly)))
		}
		return flush(t)
	}
	if v.ExportDue {
		row(t, "Warning", exportDueWarning)
	}
	row(t, "Target", v.Settings.Target)
	if len(v.Settings.SpecRecipients) > 0 {
		row(t, "Extra recipients", strings.Join(v.Settings.SpecRecipients, ", "))
	}
	row(t, "Schedule", fmt.Sprintf("every %d h, newest %d kept", v.Settings.EveryHours, v.Settings.Keep))
	if v.Last != nil {
		row(t, "Last snapshot", v.Last.Name)
	}
	if v.Taking {
		row(t, "Status", "Taking a snapshot")
	}
	if v.Error != "" {
		row(t, "Failed", v.Error)
	}
	if v.Next != nil {
		row(t, "Next", v.Next.UTC().Format(time.RFC3339))
	}
	return flush(t)
}

func (o *applianceOptions) setUpBackupsCommand() *cobra.Command {
	var req struct {
		Target          string `json:"target"`
		EveryHours      int    `json:"everyHours"`
		Keep            int    `json:"keep"`
		AccessKeyID     string `json:"accessKeyID,omitempty"`
		SecretAccessKey string `json:"secretAccessKey,omitempty"`
		UseTargetKey    bool   `json:"useTargetKey,omitempty"`
		Passphrase      string `json:"passphrase"`
		// SpecRecipients replace the stored ones, so that a run without any removes them.
		SpecRecipients []string `json:"specRecipients,omitempty"`
	}
	var secretFile, passphraseFile string
	cmd := &cobra.Command{
		Use:   "set-up",
		Short: "Back the management cluster's etcd up to a backup target on a schedule",
		Long: `Back the management cluster's etcd up to a backup target on a schedule. A passphrase the
appliance requires comes from --passphrase-file or KUBEHENGE_PASSPHRASE. The target's secret access key comes from
--secret-access-key-file or KUBEHENGE_SECRET_ACCESS_KEY. Without one, a key of the backups' own is kept,
and the target's is taken where there is none or with --use-target-key.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var err error
			if req.Passphrase, err = secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE"); err != nil {
				return err
			}
			if req.SecretAccessKey, err = secretFrom(secretFile, "KUBEHENGE_SECRET_ACCESS_KEY"); err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				raw, err := s.call(ctx, http.MethodPut, "/api/appliance/etcd-backups", req, nil)
				if err != nil {
					return err
				}
				return o.printBackupsAnswer(cmd, raw)
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&req.Target, "target", "", "the backup target, by its name in the management cluster's settings")
	f.IntVar(&req.EveryHours, "every-hours", appliance.DefaultEtcdBackupHours, "hours between snapshots")
	f.IntVar(&req.Keep, "keep", appliance.DefaultEtcdBackupKeep, "how many snapshots to keep")
	f.StringVar(&req.AccessKeyID, "access-key-id", "", "an access key ID of the backups' own, or empty")
	f.BoolVar(&req.UseTargetKey, "use-target-key", false, "take the target's key and drop one of the backups' own")
	f.StringVar(&secretFile, "secret-access-key-file", "", "file holding the secret access key, else KUBEHENGE_SECRET_ACCESS_KEY holds it")
	f.StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	f.StringArrayVar(&req.SpecRecipients, "spec-recipient", nil, "an age public key (age1pq1...) that every cluster spec's Secrets are also sealed to, repeatable")
	_ = cmd.MarkFlagRequired("target")
	o.outputFlag(cmd)
	return cmd
}

const passphraseFileUsage = "file holding the state passphrase, where the appliance requires one, else KUBEHENGE_PASSPHRASE holds it"

func (o *applianceOptions) printBackupsAnswer(cmd *cobra.Command, raw []byte) error {
	if o.output != "" {
		return printAnswer(cmd, raw, o.output)
	}
	var v appliance.EtcdBackupStatus
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("the interface's answer: %w", err)
	}
	return printBackups(cmd, &v)
}

func (o *applianceOptions) backupsOffCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "off",
		Short: "Stop backing the management cluster's etcd up, keeping the snapshots in the target",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodDelete, "/api/appliance/etcd-backups", nil, nil); err != nil {
					return err
				}
				return say(cmd, "Backups off")
			})
		},
	}
	return cmd
}

func (o *applianceOptions) snapshotsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshots",
		Short: "List the management cluster's snapshots in the backup target, newest first",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v struct {
					Snapshots []provisioner.EtcdSnapshot `json:"snapshots"`
					Error     string                     `json:"error"`
				}
				if err := o.get(ctx, cmd, s, "/api/appliance/etcd-backups/snapshots", &v); err != nil {
					return err
				}
				if v.Error != "" {
					return errors.New(v.Error)
				}
				t := table(cmd)
				row(t, "NAME", "TAKEN", "KUBERNETES", "SIZE")
				for i := range v.Snapshots {
					sn := &v.Snapshots[i]
					row(t, sn.Name, sn.Time.UTC().Format(time.RFC3339), sn.KubernetesVersion, strconv.FormatInt(sn.Size, 10))
				}
				return flush(t)
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}

func (o *applianceOptions) takeSnapshotCommand() *cobra.Command {
	wait := true
	timeout := snapshotWait
	cmd := &cobra.Command{
		Use:   "take",
		Short: "Take a snapshot of the management cluster's etcd now",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var before appliance.EtcdBackupStatus
				if _, err := s.call(ctx, http.MethodGet, "/api/appliance/etcd-backups", nil, &before); err != nil {
					return err
				}
				if _, err := s.call(ctx, http.MethodPost, "/api/appliance/etcd-backups/snapshots", nil, nil); err != nil {
					return err
				}
				if !wait {
					return say(cmd, "Taking a snapshot")
				}
				taken, err := s.untilTaken(ctx, &before, timeout)
				if err != nil {
					return err
				}
				return say(cmd, "Taken: "+taken)
			})
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", true, "wait until the snapshot is stored")
	cmd.Flags().DurationVar(&timeout, "timeout", snapshotWait, "how long to wait before failing, while the snapshot goes on in the appliance")
	return cmd
}

// untilTaken waits for the snapshot asked for after before, and returns its name.
func (s *applianceSession) untilTaken(ctx context.Context, before *appliance.EtcdBackupStatus, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		var now appliance.EtcdBackupStatus
		err := retryPoll(ctx, func() error {
			_, callErr := s.call(ctx, http.MethodGet, "/api/appliance/etcd-backups", nil, &now)
			return callErr
		})
		if err != nil {
			return "", fmt.Errorf("stopped waiting for the snapshot, which goes on in the appliance: %w", err)
		}
		switch {
		case now.Taking:
		case now.Last != nil && (before.Last == nil || now.Last.Name != before.Last.Name):
			return now.Last.Name, nil
		case now.Failed != nil && (before.Failed == nil || now.Failed.After(*before.Failed)):
			return "", errors.New(now.Error)
		}
		if err := pause(ctx); err != nil {
			return "", fmt.Errorf("stopped waiting for the snapshot, which goes on in the appliance: %w", err)
		}
	}
}

func (o *applianceOptions) restoreEtcdCommand() *cobra.Command {
	return o.snapshotRunCommand(&snapshotRun{
		use:   "restore SNAPSHOT",
		short: "Restore the management cluster's etcd from a snapshot, losing every change since",
		long: `Restore the management cluster's etcd from a snapshot. It wipes etcd on every control-plane
node and restores the snapshot. Every cluster and every change made since goes back to how it was
then. A passphrase the appliance requires comes from --passphrase-file or KUBEHENGE_PASSPHRASE.`,
		action: actionRestore, started: "Restoring from ", done: "Restored from ",
	})
}

func (o *applianceOptions) takeOverCommand() *cobra.Command {
	var passphraseFile string
	var overwrite bool
	cmd := &cobra.Command{
		Use:   "take-over",
		Short: "Apply this appliance's state after a newer one changed the management cluster",
		Long: `Make this appliance's state the one the management cluster follows, after a snapshot rollback,
an older backup or a second appliance made changes it does not know. The next apply undoes them, so it
needs --overwrite. A required passphrase comes from --passphrase-file or KUBEHENGE_PASSPHRASE.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !overwrite {
				return errors.New("take-over undoes the newer changes at the next apply. Give --overwrite to go ahead")
			}
			passphrase, err := secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE")
			if err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodPost, "/api/setup/take-over", map[string]string{"passphrase": passphrase}, nil); err != nil {
					return err
				}
				return say(cmd, "Taken over. The next apply brings the management cluster to this state")
			})
		},
	}
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "undo the newer changes at the next apply")
	cmd.Flags().StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	return cmd
}

func (o *applianceOptions) reconnectCommand() *cobra.Command {
	var passphraseFile string
	cmd := &cobra.Command{
		Use:   "reconnect",
		Short: "Get a new token for the management cluster after the appliance's ran out",
		Long: `Get the appliance a new token for the management cluster from the state, after its token ran out
while it was off. The appliance does this itself unless it requires a passphrase, which comes from
--passphrase-file or KUBEHENGE_PASSPHRASE.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			passphrase, err := secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE")
			if err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodPost, "/api/setup/reconnect", map[string]string{passphraseField: passphrase}, nil); err != nil {
					return err
				}
				return say(cmd, "Reconnected to the management cluster")
			})
		},
	}
	cmd.Flags().StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	return cmd
}

func (o *applianceOptions) cancelCommand() *cobra.Command {
	var noWait bool
	timeout := restoreWait
	cmd := &cobra.Command{
		Use:   "cancel",
		Short: "Stop the apply or removal of the management cluster under way",
		Long: `Stop the apply or removal of the management cluster under way. OpenTofu finishes the calls it is
making and saves its state, so applying again carries on from there.

It waits until the run has ended, then exits 0 whatever state the run ended in. --no-wait returns once
the cancel is asked for.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodPost, "/api/setup/cancel", nil, nil); err != nil {
					return err
				}
				if err := say(cmd, "Cancelling. The run ends once OpenTofu has saved its state"); err != nil || noWait {
					return err
				}
				job, err := s.untilJobEnded(ctx, cmd.ErrOrStderr(), timeout)
				if err != nil {
					return err
				}
				return say(cmd, "The run ended: "+job.State)
			})
		},
	}
	waitFlags(cmd.Flags(), &noWait, &timeout, restoreWait)
	return cmd
}

func (o *applianceOptions) statePassphraseCommand() *cobra.Command {
	var passphraseFile, newFile string
	var require, off bool
	cmd := &cobra.Command{
		Use:   "state-passphrase",
		Short: "Require a passphrase to open the management cluster's state, or stop requiring one",
		Long: `Require a passphrase to open the management cluster's state, or stop requiring one. The appliance
keeps the state's key by default, and the signed-in user's privileges are the only check. With
--require, every action that opens the state asks for the new passphrase, from --new-passphrase-file or
KUBEHENGE_NEW_PASSPHRASE. Automatic upgrades then store it. With --off, the appliance keeps the key
again. The passphrase required so far comes from --passphrase-file or KUBEHENGE_PASSPHRASE.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if require == off {
				return errors.New("give --require or --off")
			}
			passphrase, err := secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE")
			if err != nil {
				return err
			}
			next := ""
			if require {
				if next, err = secretFrom(newFile, "KUBEHENGE_NEW_PASSPHRASE"); err != nil {
					return err
				}
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				body := map[string]any{"required": require, passphraseField: passphrase, "newPassphrase": next}
				if _, err := s.call(ctx, http.MethodPut, "/api/setup/state-passphrase", body, nil); err != nil {
					return err
				}
				if require {
					return say(cmd, "Required. Every action that opens the management cluster's state asks for the passphrase. The old key still opens older exports and backups")
				}
				return say(cmd, "The appliance keeps the state's key again. The old key still opens older exports and backups")
			})
		},
	}
	f := cmd.Flags()
	f.BoolVar(&require, "require", false, "require a new passphrase")
	f.BoolVar(&off, "off", false, "stop requiring a passphrase")
	f.StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	f.StringVar(&newFile, "new-passphrase-file", "", "file holding the new passphrase, else KUBEHENGE_NEW_PASSPHRASE holds it")
	return cmd
}

func (o *applianceOptions) managementUpgradesCommand() *cobra.Command {
	var passphraseFile string
	var on, off, newToken bool
	cmd := &cobra.Command{
		Use:   "management-upgrades",
		Short: "Switch automatic upgrades of the management cluster on or off, or give them a new token",
		Long: `Switch automatic upgrades of the management cluster on or off. They are on from the first apply
until switched off. --on also renews them after a restore lost their key. Where the state requires a passphrase, --on asks for it, from --passphrase-file or
KUBEHENGE_PASSPHRASE.

--new-token replaces the Proxmox VE API token they act with, while they stay on. The new token is made
and checked first, and the old one is deleted only once the new one is kept.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(slices.DeleteFunc([]bool{on, off, newToken}, func(chosen bool) bool { return !chosen })) != 1 {
				return errors.New("give --on, --off or --new-token")
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				const path = "/api/appliance/upgrades/management"
				switch {
				case newToken:
					return newUpgradeToken(ctx, cmd, s, path+"/token")
				case off:
					return callThenSay(ctx, cmd, s, http.MethodDelete, path, nil, "Off. The appliance keeps nothing to apply the management cluster with")
				}
				passphrase, err := secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE")
				if err != nil {
					return err
				}
				return callThenSay(ctx, cmd, s, http.MethodPut, path, map[string]string{passphraseField: passphrase}, "On. The management cluster follows each Kubehenge upgrade in the upgrade hour")
			})
		},
	}
	f := cmd.Flags()
	f.BoolVar(&on, "on", false, "switch them on")
	f.BoolVar(&off, "off", false, "switch them off")
	f.BoolVar(&newToken, "new-token", false, "replace their API token")
	f.StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	return cmd
}

func newUpgradeToken(ctx context.Context, cmd *cobra.Command, s *applianceSession, path string) error {
	var answer struct {
		Left string `json:"left"`
	}
	if _, err := s.call(ctx, http.MethodPost, path, nil, &answer); err != nil {
		return err
	}
	if answer.Left != "" {
		return say(cmd, "New token. The old token "+answer.Left+" is left. Delete it in Proxmox VE")
	}
	return say(cmd, "New token. The old one is deleted")
}

func callThenSay(ctx context.Context, cmd *cobra.Command, s *applianceSession, method, path string, body any, done string) error {
	if _, err := s.call(ctx, method, path, body, nil); err != nil {
		return err
	}
	return say(cmd, done)
}

// untilJobEnds follows the appliance's run until it ends, for at most timeout. It prints its log as
// it grows, and asks again for as long as pollOutage after polls fail, as a restarting service does.
func (s *applianceSession) untilJobEnds(ctx context.Context, out io.Writer, timeout time.Duration) error {
	job, err := s.untilJobEnded(ctx, out, timeout)
	if err != nil {
		return err
	}
	if job.State == appliance.StateFailed {
		return fmt.Errorf("%s\nTo report it, write the bundle with: kubehenge diagnose --management", job.Error)
	}
	return nil
}

// untilJobEnded is untilJobEnds without a verdict on how the run ended: it returns the run.
func (s *applianceSession) untilJobEnded(ctx context.Context, out io.Writer, timeout time.Duration) (*appliance.JobView, error) {
	var ended *appliance.JobView
	printed := 0
	err := follow(ctx, timeout, "the run", "the appliance, so follow it on the Runs page of the interface", func(ctx context.Context) (bool, error) {
		var v struct {
			Job *appliance.JobView `json:"job"`
		}
		if _, err := s.call(ctx, http.MethodGet, "/api/setup", nil, &v); err != nil {
			return false, err
		}
		if v.Job == nil {
			return true, errors.New("the interface shows no run")
		}
		printed = printLog(out, v.Job, printed)
		if v.Job.State == appliance.StateSucceeded || v.Job.State == appliance.StateFailed {
			ended = v.Job
			return true, nil
		}
		return false, nil
	})
	return ended, err
}

// printLog prints the lines of the run's log after the first printed, and returns how many there
// are. The view holds only the last lines of a long log.
func printLog(out io.Writer, job *appliance.JobView, printed int) int {
	total := max(job.Lines, len(job.Log))
	first := len(job.Log) - (total - printed)
	for _, line := range job.Log[max(first, 0):] {
		_, _ = fmt.Fprintln(out, line)
	}
	return total
}

// signedIn does what the command asks as the login's user.
func (*applianceOptions) signedIn(cmd *cobra.Command, do func(context.Context, *applianceSession) error) error {
	s, err := openAppliance(cmd.Context())
	if err != nil {
		return err
	}
	if err = do(cmd.Context(), s); errors.Is(err, errSkipPrint) {
		return nil
	}
	return err
}

// get reads path into v, or prints the answer as it is with --output and returns errSkipPrint.
func (o *applianceOptions) get(ctx context.Context, cmd *cobra.Command, s *applianceSession, path string, v any) error {
	raw, err := s.call(ctx, http.MethodGet, path, nil, v)
	if err != nil {
		return err
	}
	if o.output != "" {
		if err := printAnswer(cmd, raw, o.output); err != nil {
			return err
		}
		return errSkipPrint
	}
	return nil
}

// secretFrom reads a secret from file, when named, else from the environment variable env.
func secretFrom(file, env string) (string, error) {
	if file == "" {
		return os.Getenv(env), nil
	}
	raw, err := readNamedFile(file)
	if err != nil {
		return "", err
	}
	return string(trimNewline(raw)), nil
}

// readNamedFile reads a file the person running the command named. Its error names the file once,
// where the system's own names it twice.
func readNamedFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the file the person running the command named
	var pathErr *fs.PathError
	switch {
	case err == nil:
		return raw, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%s does not exist. Give the path of an existing file", path)
	case errors.As(err, &pathErr):
		return nil, fmt.Errorf("reading %s: %w", path, pathErr.Err)
	}
	return nil, fmt.Errorf("reading %s: %w", path, err)
}

// retryPoll asks again after a failed poll, as a restarting interface or a proxy's 502 fails one.
// It returns the last failure, at once when ctx has ended.
func retryPoll(ctx context.Context, poll func() error) error {
	var err error
	for try := range pollTries {
		if err = poll(); err == nil || ctx.Err() != nil {
			return err
		}
		if try < pollTries-1 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(pollRetryPause):
			}
		}
	}
	return err
}

func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // wrapped by the caller
	case <-time.After(appliancePoll):
		return nil
	}
}

func table(cmd *cobra.Command) *tabwriter.Writer {
	return tabwriter.NewWriter(cmd.OutOrStdout(), 0, tabWidth, columnGap, ' ', 0)
}

func row(t *tabwriter.Writer, cells ...string) {
	_, _ = fmt.Fprintln(t, strings.Join(cells, "\t"))
}

func flush(t *tabwriter.Writer) error {
	if err := t.Flush(); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	return nil
}

func say(cmd *cobra.Command, line string) error {
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	return nil
}

// printAnswer writes the interface's JSON answer as it is, or as YAML for --output yaml.
func printAnswer(cmd *cobra.Command, raw []byte, format string) error {
	out := append(bytes.TrimSpace(raw), '\n')
	if format == outputYAML {
		var err error
		if out, err = yaml.JSONToYAML(raw); err != nil {
			return fmt.Errorf("writing the answer as YAML: %w", err)
		}
	}
	if _, err := cmd.OutOrStdout().Write(out); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	return nil
}

// none is what a setting that is not set shows as.
const none = "None"

func orNone(s string) string {
	if s == "" {
		return none
	}
	return s
}
