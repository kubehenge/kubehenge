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

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

var switchableAddons = []string{"headlamp", "monitoring", "logs", "certificates", "istio", "clusterMesh"}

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
	var schedule, zone string
	var days int
	cmd := &cobra.Command{
		Use:   "backup-schedule NAME",
		Short: "Set when a cluster's backups run, in which time zone, and how many days they are kept",
		Long: "Set the schedule of a cluster's Velero backups: a cron expression, its time zone and the days a\n" +
			"backup is kept. A setting left out stays as it is. Backups must be set up for the cluster already.",
		Example: "  kubehenge cluster backup-schedule web --schedule \"0 3 * * *\" --time-zone Europe/Zurich --retention-days 14",
		Args:    argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			f := cmd.Flags()
			if !f.Changed("schedule") && !f.Changed("time-zone") && !f.Changed("retention-days") {
				return errors.New("give --schedule, --time-zone, --retention-days or a mix")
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
			return o.change(withGeneration(cmd.Context(), generation), cmd.OutOrStdout(), args[0], map[string]any{variablesKey: map[string]any{"backups": backups}})
		},
	}
	cmd.Flags().StringVar(&schedule, "schedule", "", "when backups run, as a cron expression such as \"0 3 * * *\"")
	cmd.Flags().StringVar(&zone, "time-zone", "", "the IANA time zone the schedule is in")
	cmd.Flags().IntVar(&days, "retention-days", 0, "the days a backup is kept")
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

func (o *clusterOptions) pluginCommand() *cobra.Command {
	var settingsFile string
	cmd := &cobra.Command{Use: pluginWord, Short: "Switch an installed plugin's add-on on or off for a cluster"}
	add := &cobra.Command{
		Use:   "add CLUSTER PLUGIN",
		Short: "Add a plugin's add-on, or change its settings",
		Args:  argsSay(cobra.ExactArgs(2), "give the cluster's name and the plugin's"),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, err := pluginSettings(settingsFile)
			if err != nil {
				return err
			}
			return o.setPlugin(cmd, args[0], func(chosen map[string]any) error {
				entry, held := chosen[args[1]].(map[string]any)
				if !held {
					entry = map[string]any{}
				}
				if settingsFile != "" {
					entry["settings"] = settings
				}
				chosen[args[1]] = entry
				return nil
			})
		},
	}
	add.Flags().StringVar(&settingsFile, "settings", "", pluginSettingsUsage)
	remove := &cobra.Command{
		Use:   "remove CLUSTER PLUGIN",
		Short: "Remove a plugin's add-on from a cluster",
		Args:  argsSay(cobra.ExactArgs(2), "give the cluster's name and the plugin's"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.setPlugin(cmd, args[0], func(chosen map[string]any) error {
				if _, on := chosen[args[1]]; !on {
					return fmt.Errorf("%s does not have the plugin %s", args[0], args[1])
				}
				delete(chosen, args[1])
				return nil
			})
		},
	}
	for _, sub := range []*cobra.Command{add, remove} {
		o.namespaceFlag(sub.Flags())
		o.changeFlags(sub.Flags())
		cmd.AddCommand(sub)
	}
	return cmd
}

func (o *clusterOptions) setPlugin(cmd *cobra.Command, name string, edit func(map[string]any) error) error {
	ctx := cmd.Context()
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	chosen, generation, err := o.variableOf(ctx, path, provisioner.PluginsVariable)
	if err != nil {
		return err
	}
	if err = edit(chosen); err != nil {
		return err
	}
	return o.change(withGeneration(ctx, generation), cmd.OutOrStdout(), name,
		map[string]any{variablesKey: map[string]any{provisioner.PluginsVariable: chosen}})
}
