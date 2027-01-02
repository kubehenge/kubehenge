package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

var switchableAddons = []string{"headlamp", "monitoring", "logs", "certificates", "istio", "clusterMesh", "scanning"}

func (o *clusterOptions) variableOf(ctx context.Context, path, name string) (map[string]any, int64, error) {
	body, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, 0, err
	}
	var view struct {
		Generation int64                      `json:"generation"`
		Variables  map[string]json.RawMessage `json:"variables"`
	}
	if err = json.Unmarshal(body, &view); err != nil {
		return nil, 0, fmt.Errorf("reading the cluster: %w", err)
	}
	held := map[string]any{}
	if raw, ok := view.Variables[name]; ok {
		if err = json.Unmarshal(raw, &held); err != nil {
			return nil, 0, fmt.Errorf("reading the cluster's %s: %w", name, err)
		}
	}
	return held, view.Generation, nil
}

func (o *clusterOptions) addonCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "addon",
		Short: "Switch a cluster's add-on on or off",
		Long: "Switch an add-on on or off: " + strings.Join(switchableAddons, ", ") + ".\n\n" +
			"The add-on's other settings stay as the cluster has them. Switching monitoring off switches logs\n" +
			"off too, as the interface does. Where an add-on needs more than its switch, such as a backup\n" +
			"target, \"cluster create -f\" or kubectl sets it.",
	}
	for _, on := range []bool{true, false} {
		verb := "enable"
		if !on {
			verb = "disable"
		}
		sub := &cobra.Command{
			Use:   verb + " NAME ADDON",
			Short: strings.ToUpper(verb[:1]) + verb[1:] + " an add-on of a cluster",
			Args:  argsSay(cobra.ExactArgs(2), "give the cluster's name and the add-on's: "+strings.Join(switchableAddons, ", ")),
			RunE:  func(cmd *cobra.Command, args []string) error { return o.switchAddon(cmd, args[0], args[1], verb) },
		}
		o.namespaceFlag(sub.Flags())
		o.changeFlags(sub.Flags())
		cmd.AddCommand(sub)
	}
	return cmd
}

func (o *clusterOptions) backupScheduleCommand() *cobra.Command {
	var schedule, zone, second string
	var days int
	cmd := &cobra.Command{
		Use:   "backup-schedule NAME",
		Short: "Set a cluster's backup schedule, time zone, retention and second target",
		Long: "Set the schedule of a cluster's Velero backups: a cron expression, its time zone and the days a\n" +
			"backup is kept. A setting left out stays as it is. Backups must be set up for the cluster already.\n\n" +
			"--second-target names another backup target, which gets a copy of its own. Its access key is the\n" +
			"cluster's backup-second credential, or with sharedCredential the target's. Empty removes it and\n" +
			"leaves its stored backups alone.",
		Example: "  kubehenge cluster backup-schedule web --schedule \"0 3 * * *\" --time-zone Europe/Zurich --retention-days 14",
		Args:    argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			f := cmd.Flags()
			if !f.Changed("schedule") && !f.Changed("time-zone") && !f.Changed("retention-days") && !f.Changed("second-target") {
				return errors.New("give --schedule, --time-zone, --retention-days, --second-target or a mix")
			}
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			backups, generation, err := o.variableOf(cmd.Context(), path, "backups")
			if err != nil {
				return err
			}
			if !enabledIn(backups) {
				return errors.New("backups are not set up for this cluster")
			}
			if f.Changed("schedule") {
				backups["schedule"] = schedule
			}
			if f.Changed("time-zone") {
				backups["timeZone"] = zone
			}
			if f.Changed("retention-days") {
				backups["retentionDays"] = days
			}
			if f.Changed("second-target") {
				backups["secondTarget"] = second
				if second == "" {
					delete(backups, "secondTarget")
				}
			}
			return o.change(withGeneration(cmd.Context(), generation), cmd.OutOrStdout(), args[0], map[string]any{variablesKey: map[string]any{"backups": backups}})
		},
	}
	cmd.Flags().StringVar(&schedule, "schedule", "", "when backups run, as a cron expression such as \"0 3 * * *\"")
	cmd.Flags().StringVar(&zone, "time-zone", "", "the IANA time zone the schedule is in")
	cmd.Flags().IntVar(&days, "retention-days", 0, "the days a backup is kept")
	cmd.Flags().StringVar(&second, "second-target", "", "a second backup target, empty for none")
	o.namespaceFlag(cmd.Flags())
	o.changeFlags(cmd.Flags())
	return cmd
}

func enabledIn(variable map[string]any) bool {
	on, ok := variable["enabled"].(bool)
	return ok && on
}

func (o *clusterOptions) switchAddon(cmd *cobra.Command, name, addon, verb string) error {
	ctx := cmd.Context()
	on := verb == "enable"
	if !slices.Contains(switchableAddons, addon) {
		return fmt.Errorf("no add-on %q: give %s", addon, strings.Join(switchableAddons, ", "))
	}
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	held, generation, err := o.variableOf(ctx, path, addon)
	if err != nil {
		return err
	}
	held["enabled"] = on
	vars := map[string]any{addon: held}
	if addon == "monitoring" && !on {
		if logs, _, logsErr := o.variableOf(ctx, path, "logs"); logsErr == nil && enabledIn(logs) {
			logs["enabled"] = false
			vars["logs"] = logs
		}
	}
	if err = o.change(withGeneration(ctx, generation), cmd.OutOrStdout(), name, map[string]any{variablesKey: vars}); err != nil {
		return err
	}
	if !o.dryRun {
		done := "enabled"
		if !on {
			done = "disabled"
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", addon, done)
	}
	return nil
}
