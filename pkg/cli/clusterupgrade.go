package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/ui"
)

// versionFlag is the flag and the API field that carry the Kubernetes version.
const versionFlag = "version"

var isoDate = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)

// localDates writes the dates in the interface's text, which keeps them as 2026-10-13, as the
// interface writes a date: 13 Oct 2026.
func localDates(text string) string {
	return isoDate.ReplaceAllStringFunc(text, func(day string) string {
		if t, err := time.Parse(time.DateOnly, day); err == nil {
			return t.Format("2 Jan 2006")
		}
		return day
	})
}

// upgradeChecks is what the interface found an upgrade would run into inside the cluster.
type upgradeChecks struct {
	Lines []string `json:"lines"`
}

// needVersion is the refusal of an upgrade command given no version, with the command that works.
func needVersion(name, command string) error {
	return fmt.Errorf("no version given. Run kubehenge cluster %s %s --version v1.37.2", command, name)
}

func (o *clusterOptions) upgradeCommand() *cobra.Command {
	var version string
	var yes bool
	cmd := &cobra.Command{
		Use:   "upgrade NAME --version VERSION",
		Short: "Upgrade a cluster's Kubernetes, after listing the removed APIs and fail-closed webhooks it meets",
		Long: `Upgrade a cluster's Kubernetes to the version given, one minor version at a time.

It first lists what the upgrade would break, and asks before it goes on. --yes skips the question,
and a command with no terminal on standard input refuses without it. A cluster already set to the
version is left as it is.

It then waits until the version runs on every machine, one line per status on standard error. It exits
non-zero with the reason when the interface shows the cluster as failed or --timeout passes, and
--no-wait returns once the upgrade is asked for.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if version == "" {
				return needVersion(args[0], "upgrade")
			}
			in, out := cmd.InOrStdin(), cmd.OutOrStdout()
			return o.upgrade(cmd.Context(), out, args[0], version, func() bool { return yes || confirmed(in, cmd.ErrOrStderr()) })
		},
	}
	cmd.Flags().StringVar(&version, versionFlag, "", "the Kubernetes version to upgrade to")
	cmd.Flags().BoolVar(&yes, "yes", false, "upgrade without asking when the checks list something")
	o.namespaceFlag(cmd.Flags())
	o.dryRunFlag(cmd.Flags())
	o.waitFlags(cmd.Flags(), upgradeWait)
	return cmd
}

func (o *clusterOptions) acceptUpgradeCommand() *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:   "accept-upgrade NAME --version VERSION",
		Short: "Let the automatic upgrade go ahead past what it waits for",
		Long: `Accept the removed APIs and fail-closed webhooks an upgrade to the version meets, for the automatic
upgrade to that minor version. The cluster keeps what was accepted in the annotation
kubehenge.dev/acknowledged-upgrade-findings, which kubectl can set too. An API in use that was not
listed holds the automatic upgrade again.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if version == "" {
				return needVersion(args[0], "accept-upgrade")
			}
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			body, err := o.call(cmd.Context(), http.MethodPost, path+"/upgrade-checks/accept?version="+url.QueryEscape(version), nil)
			if err != nil {
				return err
			}
			var found upgradeChecks
			if err := json.Unmarshal(body, &found); err != nil {
				return fmt.Errorf("reading the answer: %w", err)
			}
			out := cmd.OutOrStdout()
			for _, line := range found.Lines {
				_, _ = fmt.Fprintf(out, "  - %s\n", localDates(line))
			}
			_, _ = fmt.Fprintf(out, "accepted for the automatic upgrade of %s to %s\n", args[0], version)
			return nil
		},
	}
	cmd.Flags().StringVar(&version, versionFlag, "", "the Kubernetes version the automatic upgrade goes to")
	o.namespaceFlag(cmd.Flags())
	return cmd
}

// upgrade lists what the upgrade meets and, when it lists something, goes on only if goOn says so.
func (o *clusterOptions) upgrade(ctx context.Context, out io.Writer, name, version string, goOn func() bool) error {
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	if err = o.available(ctx, path, "upgrade"); err != nil {
		return err
	}
	same, err := o.upgradeRule(ctx, path, version)
	if err != nil {
		return err
	}
	if same {
		return o.saySet(ctx, out, name, version, path)
	}
	paused := !o.dryRun && o.warnIfPaused(ctx, path, name)
	body, err := o.call(ctx, http.MethodGet, path+"/upgrade-checks?version="+url.QueryEscape(version), nil)
	if err != nil {
		return err
	}
	var found upgradeChecks
	if err = json.Unmarshal(body, &found); err != nil {
		return fmt.Errorf("reading the upgrade checks: %w", err)
	}
	for _, line := range found.Lines {
		if strings.Contains(line, "is no Kubernetes version") {
			return fmt.Errorf("%q is no Kubernetes version: write it like v1.36.5", version)
		}
	}
	if len(found.Lines) > 0 {
		_, _ = fmt.Fprintf(o.errOut, "Upgrading %s to %s would run into:\n", name, version)
		for _, line := range found.Lines {
			_, _ = fmt.Fprintf(o.errOut, "  - %s\n", localDates(line))
		}
		if !o.dryRun && !goOn() {
			return errors.New("upgrade cancelled: add --yes to go past the list")
		}
	}
	if o.dryRun {
		return o.showPlan(ctx, out, path, name, map[string]any{versionFlag: version})
	}
	body, err = o.call(ctx, http.MethodPatch, path, map[string]any{versionFlag: version})
	if err != nil {
		return err
	}
	var said []string
	if paused {
		said = []string{ui.PausedWarning}
	}
	o.sayWarnings(body, said)
	_, _ = fmt.Fprintf(out, "cluster %s upgrading to %s\n", name, version)
	if paused {
		_, _ = fmt.Fprintf(out, "It takes effect when cluster %s is resumed\n", name)
		return nil
	}
	return o.await(ctx, name, path, goalUpgrade)
}

// saySet says the cluster is set to version already, and waits for an upgrade to it still under way.
func (o *clusterOptions) saySet(ctx context.Context, out io.Writer, name, version, path string) error {
	if _, err := fmt.Fprintf(out, "cluster %s is already set to %s\n", name, version); err != nil {
		return wrapPrint(err)
	}
	if o.dryRun {
		return nil
	}
	return o.await(ctx, name, path, goalUpgrade)
}

// upgradeRule refuses a version the cluster cannot go to, before the checks and the question, as the
// interface's webhook would after them. It reports a cluster already set to the version, which is
// nothing to do.
func (o *clusterOptions) upgradeRule(ctx context.Context, path, version string) (bool, error) {
	body, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return false, err
	}
	var running struct {
		Version string `json:"version"`
		Running string `json:"running"`
	}
	if json.Unmarshal(body, &running) != nil {
		return false, nil //nolint:nilerr // the interface checks the version again when it changes it.
	}
	if running.Version == version {
		return true, nil
	}
	if msg := provisioner.UpgradeRule(cmp.Or(running.Running, running.Version), version); msg != "" {
		return false, errors.New(msg)
	}
	return false, nil
}

// confirmed asks whether to go on and reads the answer, no for anything but y or yes.
func confirmed(in io.Reader, out io.Writer) bool {
	return confirmedWith(in, out, "Upgrade anyway? [y/N] ")
}

// confirmedWith is confirmed with its own question.
func confirmedWith(in io.Reader, out io.Writer, question string) bool {
	// A pipe or a file that is no terminal may never answer, and a script cannot see the question.
	if f, ok := in.(*os.File); ok && !isTerminal(f) {
		return false
	}
	_, _ = fmt.Fprint(out, question)
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil {
		// No terminal echoed the answer's line break, so the error would share the prompt's line.
		_, _ = fmt.Fprintln(out)
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}
