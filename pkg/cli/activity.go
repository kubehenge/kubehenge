package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
)

// activityEntry is one thing a user did through the interface, as it answers it.
type activityEntry struct {
	At        time.Time         `json:"at"`
	User      string            `json:"user"`
	What      string            `json:"what"`
	Cluster   string            `json:"cluster,omitempty"`
	Assistant string            `json:"assistant,omitempty"`
	Failed    bool              `json:"failed,omitempty"`
	Details   map[string]string `json:"details,omitempty"`
	Changes   []valueChange     `json:"changes,omitempty"`
	More      int               `json:"more,omitempty"`
}

type valueChange struct {
	Name string `json:"name"`
	Was  string `json:"was"`
	Is   string `json:"is"`
	Cut  bool   `json:"cut,omitempty"`
}

type activityAnswer struct {
	Entries []activityEntry `json:"entries"`
	Error   string          `json:"error,omitempty"`
}

const activityDefaultDays = 7

func (o *applianceOptions) activityCommand() *cobra.Command {
	var days int
	var cluster string
	cmd := &cobra.Command{
		Use:   "activity",
		Short: "Show who did what through the interface, newest first",
		Long: `Show who did what through the interface, newest first: sign-ins, refused sign-ins and every
change. The activity of the whole appliance needs Sys.Audit on /. With --cluster, seeing that cluster
is enough. --output carries the management cluster's events of the last day too.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := "/api/activity"
			if cluster != "" {
				ns, name, ok := strings.Cut(cluster, "/")
				if !ok || ns == "" || name == "" {
					return errors.New("--cluster takes namespace/name")
				}
				path = "/api/clusters/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/activity"
			}
			path += "?days=" + strconv.Itoa(days)
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v activityAnswer
				if err := o.get(ctx, cmd, s, path, &v); err != nil {
					return err
				}
				return printActivity(cmd, &v)
			})
		},
	}
	cmd.Flags().IntVar(&days, "days", activityDefaultDays, "how many days back, up to 90")
	cmd.Flags().StringVar(&cluster, "cluster", "", "only what was done to this cluster, as namespace/name")
	o.outputFlag(cmd)
	return cmd
}

func printActivity(cmd *cobra.Command, v *activityAnswer) error {
	if v.Error != "" {
		return errors.New(v.Error)
	}
	if len(v.Entries) == 0 {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "Nothing done")
		return err //nolint:wrapcheck // a failed write to the terminal is reported as it is
	}
	t := table(cmd)
	for i := range v.Entries {
		e := &v.Entries[i]
		var details []string
		for _, k := range slices.Sorted(maps.Keys(e.Details)) {
			if k != "requestId" && k != "auditId" {
				details = append(details, k+" "+e.Details[k])
			}
		}
		what := e.What
		if e.Failed {
			what += " (failed)"
		}
		who := e.User
		if e.Assistant != "" {
			who = e.Assistant + " for " + e.User
		}
		row(t, activityTime(e.At), printable(who), printable(what), printable(e.Cluster), printable(strings.Join(details, ", ")))
	}
	if err := flush(t); err != nil {
		return err
	}
	return printChanges(cmd, v.Entries)
}

func activityTime(at time.Time) string {
	return at.Local().Format("2 Jan, 15:04") //nolint:gosmopolitan // a person reads the time in their own zone
}

// printChanges writes the long values below the table, which holds one line for each entry.
func printChanges(cmd *cobra.Command, entries []activityEntry) error {
	for i := range entries {
		e := &entries[i]
		for _, c := range e.Changes {
			name := c.Name
			if c.Cut {
				name += " (cut)"
			}
			text := "\n" + activityTime(e.At) + ", " + printable(e.Cluster+", "+name) + "\nwas:\n" + indented(c.Was) + "\nis:\n" + indented(c.Is)
			if err := say(cmd, text); err != nil {
				return err
			}
		}
		if e.More > 0 {
			left := "setting"
			if e.More > 1 {
				left += "s"
			}
			if err := say(cmd, fmt.Sprintf("and %d more %s", e.More, left)); err != nil {
				return err
			}
		}
	}
	return nil
}

// printable is a text with no control character that a terminal obeys, on one line.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, text)
}

// indented sets a value off from the lines around it, its lines cleaned one by one.
func indented(value string) string {
	lines := strings.Split(value, "\n")
	for i := range lines {
		lines[i] = "  " + printable(lines[i])
	}
	return strings.Join(lines, "\n")
}
