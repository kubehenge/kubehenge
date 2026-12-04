package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

// silenceUntilLayouts are the forms --until takes besides RFC 3339, read in the machine's time zone.
var silenceUntilLayouts = []string{"2006-01-02 15:04", "2006-01-02T15:04"}

func parseSilenceUntil(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range silenceUntilLayouts {
		//nolint:gosmopolitan // a typed time is the user's own
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("--until %q: give a time such as 2026-10-14T08:00:00Z or \"2026-10-14 08:00\"", s)
}

// silencePath is the cluster's silence, or one machine's when machine is set.
func (o *clusterOptions) silencePath(cmd *cobra.Command, cluster, machine string) (string, error) {
	path, err := o.clusterPath(cmd.Context(), cluster)
	if err != nil {
		return "", err
	}
	if machine != "" {
		path += "/machines/" + url.PathEscape(machine)
	}
	return path + "/silence", nil
}

func subjectOf(cluster, machine string) string {
	if machine != "" {
		return "machine " + machine
	}
	return "cluster " + cluster
}

func newSilenceCommand() *cobra.Command {
	o := &clusterOptions{}
	var machine, until string
	var forDuration time.Duration
	var untilChange bool
	cmd := &cobra.Command{
		Use:   "silence NAME (--for DURATION | --until TIME | --until-change)",
		Short: "Silence a cluster's or a machine's health items and alerts for a while",
		Long: `Silence a cluster, or one machine with --machine, for a while.

Its health items stay listed but count for nothing, and with the monitoring add-on its alerts are silenced
in Alertmanager too. A silence ends at its end time, at most 7 days out. --until-change ends it with the
change run that is under way, which must be running.

It sets the annotation kubehenge.dev/silence, as kubectl does. It needs the privilege to change the cluster.`,
		Example: `  kubehenge silence web --for 4h
  kubehenge silence web --machine web-w-1 --until "2026-10-14 08:00"
  kubehenge silence web --until-change`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			set := 0
			for _, given := range []bool{cmd.Flags().Changed("for"), cmd.Flags().Changed("until"), untilChange} {
				if given {
					set++
				}
			}
			if set != 1 {
				return errors.New("give one of --for, --until or --until-change")
			}
			body := map[string]any{}
			switch {
			case untilChange:
				body["change"] = true
			case cmd.Flags().Changed("for"):
				if forDuration <= 0 {
					return errors.New("--for: give a duration above zero, such as 4h")
				}
				body["until"] = time.Now().Add(forDuration).UTC().Format(time.RFC3339)
			default:
				t, err := parseSilenceUntil(until)
				if err != nil {
					return err
				}
				body["until"] = t.UTC().Format(time.RFC3339)
			}
			path, err := o.silencePath(cmd, args[0], machine)
			if err != nil {
				return err
			}
			if _, err := o.call(cmd.Context(), http.MethodPut, path, body); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s silenced\n", subjectOf(args[0], machine))
			return nil
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "silence this machine's node alone, by its name in \"kubehenge cluster get\"")
	cmd.Flags().DurationVar(&forDuration, "for", 0, "silence for this long, such as 4h")
	cmd.Flags().StringVar(&until, "until", "", "silence until this time, as RFC 3339 or \"2026-10-14 08:00\" in this machine's time zone")
	cmd.Flags().BoolVar(&untilChange, "until-change", false, "silence until the change run under way ends")
	o.namespaceFlag(cmd.Flags())
	return cmd
}

func newUnsilenceCommand() *cobra.Command {
	o := &clusterOptions{}
	var machine string
	cmd := &cobra.Command{
		Use:   "unsilence NAME",
		Short: "End the silence on a cluster or, with --machine, on one machine",
		Example: `  kubehenge unsilence web
  kubehenge unsilence web --machine web-w-1`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.silencePath(cmd, args[0], machine)
			if err != nil {
				return err
			}
			if _, err := o.call(cmd.Context(), http.MethodDelete, path, nil); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s no longer silenced\n", subjectOf(args[0], machine))
			return nil
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "end this machine's silence alone")
	o.namespaceFlag(cmd.Flags())
	return cmd
}
