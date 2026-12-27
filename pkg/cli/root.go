// Package cli is the kubehenge command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/release"
)

// NewRoot returns the kubehenge command.
func NewRoot() *cobra.Command {
	var conn pve.Config
	root := &cobra.Command{
		Use:   "kubehenge",
		Short: "Kubernetes for Proxmox VE",
		Long: `Kubernetes for Proxmox VE: create, scale, upgrade and delete clusters from a web interface or this command.

Sign-ins: "cluster", "appliance", "diagnose", "template" and "release" use that sign-in, so one
"kubehenge login" covers every command the web interface offers. If you are not signed in, "template" takes
a Proxmox VE API token and "release" and "template delete" take KUBECONFIG, as on the appliance and
in automation.

Start here: run "kubehenge install" as root on a Proxmox VE node to install the appliance, then
"kubehenge login" to sign in to its interface and "kubehenge cluster" to look after clusters.`,
		Example: `  kubehenge install
  kubehenge login https://kubehenge.example.org --user root@pam
  kubehenge cluster list`,
		Version:       release.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w: see \"%s --help\"", err, cmd.CommandPath())
	})
	// The token comes only from the environment, so it never shows in process listings.
	conn.Token = os.Getenv("KUBEHENGE_PROXMOX_TOKEN")

	root.AddGroup(&cobra.Group{ID: startGroup, Title: "Start here:"}, &cobra.Group{ID: manageGroup, Title: "Look after Kubehenge:"})
	root.AddCommand(newTemplateCommand(&conn), newControllerCommand(&conn), newServeCommand(&conn),
		newUpdateCommand(), newReleaseCommand(), newWaitCommand(), newManifestsCommand(), newEtcdSnapshotCommand(),
		newApplianceCommand(), newTokenCommand(), newDiagnoseCommand(), newTokenJobCommand(&conn), newCSIProxyCommand(&conn), newPVEProxyCommand(&conn), newBackupStoreCommand(), newClusterCommand(), newSilenceCommand(), newUnsilenceCommand(), newLoginCommand(), newLogoutCommand(), newChartsCommand(), newInstallCommand())
	hideInternalCommands(root)
	groupCommands(root)
	root.AddCommand(newVersionCommand())
	// Cobra adds its completion command only once it executes. Added here, it refuses unknown
	// commands as the other groups do.
	root.InitDefaultCompletionCmd()
	describeCompletion(root)
	plainFlagUsages(root)
	refuseUnknownCommands(root)
	refuseUnknownCommandsInHelp(root)
	silenceControllerRuntime(root)
	return root
}

// controller-runtime prints a notice 30 seconds in unless a logger is set, and takes only the first
// one, so only the commands without --log-level get the silent one.
func silenceControllerRuntime(cmd *cobra.Command) {
	if cmd.Flags().Lookup(logLevelFlag) == nil {
		nextE, next := cmd.PreRunE, cmd.PreRun
		cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
			setControllerLogger(logr.Discard())
			switch {
			case nextE != nil:
				return nextE(cmd, args)
			case next != nil:
				next(cmd, args)
			}
			return nil
		}
	}
	for _, sub := range cmd.Commands() {
		silenceControllerRuntime(sub)
	}
}

// helpRefusalKey holds where Execute takes the refusal of a --help that names no command.
type helpRefusalKey struct{}

// Execute runs root and returns what failed, a --help after an unknown command included.
func Execute(ctx context.Context, root *cobra.Command) error {
	var refused error
	cmd, err := root.ExecuteContextC(context.WithValue(ctx, helpRefusalKey{}, &refused))
	if err == nil {
		err = refused
	}
	return sayRequiredFlags(cmd, err)
}

// requiredFlags is cobra's refusal of a command run without the flags it needs.
var requiredFlags = regexp.MustCompile(`^required flag\(s\) (.+) not set$`)

// sayRequiredFlags words cobra's refusal of missing flags as the commands' own refusals read:
// "--name is required", then where the help is.
func sayRequiredFlags(cmd *cobra.Command, err error) error {
	if err == nil || cmd == nil {
		return err
	}
	m := requiredFlags.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	var names []string
	for name := range strings.SplitSeq(m[1], ", ") {
		names = append(names, "--"+strings.Trim(name, `"`))
	}
	verb := "is"
	if len(names) > 1 {
		verb = "are"
	}
	return fmt.Errorf("%s %s required: see \"%s --help\"", joinList(names, "and"), verb, cmd.CommandPath())
}

// refuseUnknownCommandsInHelp refuses a word that names none of a group's commands when --help
// follows it. Cobra prints the group's help there and succeeds without checking the word.
func refuseUnknownCommandsInHelp(root *cobra.Command) {
	help := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		words := cmd.Flags().Args()
		refused, ok := cmd.Context().Value(helpRefusalKey{}).(*error)
		if ok && len(words) > 0 && cmd.HasAvailableSubCommands() {
			*refused = unknownCommand(cmd, words[0])
			return
		}
		help(cmd, args)
	})
}

// internalCommands are the commands Kubehenge's own pods, units and tests start. No administrator
// runs them, so the help leaves them out. They still run, and "kubehenge <name> --help" still works.
var internalCommands = []string{"controller", "csi-proxy", "manifests", "update", "wait", "backup-store"}

// The groups the help lists the commands under, so that it says where to start.
const (
	startGroup  = "start"
	manageGroup = "manage"
)

// groupCommands puts the commands a new user runs first under "Start here", in the order they run.
// The rest are listed under their own heading or, for the few left, as other commands.
func groupCommands(root *cobra.Command) {
	for _, sub := range root.Commands() {
		switch sub.Name() {
		case "install", "login", "cluster", "silence", "unsilence":
			sub.GroupID = startGroup
		case "appliance", tokenCommandName, "template", "serve", "diagnose", "logout", "etcd-snapshot", "release", "charts":
			sub.GroupID = manageGroup
		}
	}
}

// newVersionCommand prints the release, as --version does, for the first thing a support request asks.
func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   versionFlag,
		Short: "Print the Kubehenge version",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return say(cmd, release.Version)
		},
	}
}

func hideInternalCommands(root *cobra.Command) {
	for _, sub := range root.Commands() {
		if slices.Contains(internalCommands, sub.Name()) {
			sub.Hidden = true
		}
	}
}

// describeCompletion replaces cobra's generic descriptions of the completion command.
func describeCompletion(root *cobra.Command) {
	completion, _, err := root.Find([]string{"completion"})
	if err != nil || completion == root {
		return
	}
	completion.Short = "Print a completion script for your shell"
	completion.Long = ""
	for _, shell := range completion.Commands() {
		shell.Short = "Print the " + shell.Name() + " completion script"
	}
}

// boolHint is what pflag adds after a switch in a help screen.
const boolHint = "[=true|false]"

// flagLine splits a line of pflag's flag list into the flag and its description.
var flagLine = regexp.MustCompile(`^( {2,6}(?:-\w, )?--\S+(?: \S+)?) {2,}(\S.*)$`)

// plainFlagUsages lists flags without the [=true|false] pflag puts after every switch, in the
// layout pflag uses.
func plainFlagUsages(root *cobra.Command) {
	// Cobra keeps its template functions in one map, which parallel roots must not write at once.
	flagUsagesFunc.Do(func() { cobra.AddTemplateFunc("flagUsages", plainFlags) })
	tmpl := root.UsageTemplate()
	tmpl = strings.ReplaceAll(tmpl, ".LocalFlags.FlagUsages", "flagUsages .LocalFlags")
	tmpl = strings.ReplaceAll(tmpl, ".InheritedFlags.FlagUsages", "flagUsages .InheritedFlags")
	root.SetUsageTemplate(tmpl)
}

var flagUsagesFunc sync.Once

func plainFlags(f *pflag.FlagSet) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, flagGap, ' ', 0)
	for line := range strings.Lines(f.FlagUsages()) {
		line = strings.TrimSuffix(line, "\n")
		if m := flagLine.FindStringSubmatch(line); m != nil {
			line = strings.Replace(m[1], boolHint, "", 1) + "\t" + m[2]
		}
		_, _ = fmt.Fprintln(w, line)
	}
	_ = w.Flush()
	return b.String()
}

// outputValue is the value of --output: json or yaml, checked as the flag is read.
type outputValue struct{ target *string }

func (v outputValue) String() string {
	if v.target == nil {
		return ""
	}
	return *v.target
}

func (v outputValue) Set(s string) error {
	if s != outputJSON && s != outputYAML {
		return errors.New("json or yaml")
	}
	*v.target = s
	return nil
}

func (outputValue) Type() string { return "string" }

// outputFlag adds -o, --output to a command that prints data. The format is json or yaml, and what
// target holds before the flag is read is the default, empty for the command's table.
func outputFlag(f *pflag.FlagSet, target *string, usage string) {
	f.VarP(outputValue{target}, "output", "o", usage)
}

// flagGap is the spaces between a flag and its description, as pflag puts them.
const flagGap = 3

// proxmoxFlags adds the flags of the commands that reach the Proxmox VE API. It returns the function
// the command calls first in its run, which checks the fallback addresses and has every client of the
// process use them.
func proxmoxFlags(f *pflag.FlagSet, conn *pve.Config) func() error {
	f.StringVar(&conn.URL, "proxmox-url", os.Getenv("KUBEHENGE_PROXMOX_URL"),
		"Proxmox VE API, such as https://pve.example.org:8006 (env KUBEHENGE_PROXMOX_URL)")
	f.StringVar(&conn.CAFile, "proxmox-ca", os.Getenv("KUBEHENGE_PROXMOX_CA"),
		"PEM file with the CA of the Proxmox VE API's certificate, else the system trust store (env KUBEHENGE_PROXMOX_CA)")
	insecure, _ := strconv.ParseBool(os.Getenv("KUBEHENGE_PROXMOX_INSECURE"))
	f.BoolVar(&conn.Insecure, "proxmox-insecure", insecure,
		"do not verify the Proxmox VE API's certificate (env KUBEHENGE_PROXMOX_INSECURE)")
	var fallbacks []string
	for u := range strings.SplitSeq(os.Getenv("KUBEHENGE_PROXMOX_FALLBACK_URLS"), ",") {
		if u = strings.TrimSpace(u); u != "" {
			fallbacks = append(fallbacks, u)
		}
	}
	f.StringSliceVar(&fallbacks, "proxmox-fallback-urls", fallbacks,
		"further https://host[:port] addresses of the Proxmox VE API, tried in order when the one in use gives no connection (comma-separated, env KUBEHENGE_PROXMOX_FALLBACK_URLS)")
	return func() error {
		if len(fallbacks) == 0 {
			return nil
		}
		return pve.SetFallbacks(conn.URL, fallbacks)
	}
}

// fallbackURLs are the addresses --proxmox-fallback-urls holds, once proxmoxFlags has added it.
func fallbackURLs(f *pflag.FlagSet) []string {
	urls, _ := f.GetStringSlice("proxmox-fallback-urls")
	return urls
}

// suggestionDistance is cobra's own default, which it sets only where it makes the suggestions itself.
const suggestionDistance = 2

// refuseUnknownCommands makes every command group fail on a word that names none of its commands.
// Cobra checks that only for the root, and prints any other group's help and succeeds.
func refuseUnknownCommands(cmd *cobra.Command) {
	if cmd.HasSubCommands() && cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = suggestionDistance
	}
	if cmd.HasSubCommands() && cmd.Run == nil && cmd.RunE == nil {
		cmd.Args = cobra.ArbitraryArgs
		cmd.RunE = groupRun
	}
	for _, sub := range cmd.Commands() {
		refuseUnknownCommands(sub)
	}
}

// groupRun prints a group's help, or refuses the word given in place of one of its commands.
func groupRun(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		if err := cmd.Help(); err != nil {
			return fmt.Errorf("printing the help: %w", err)
		}
		return nil
	}
	return unknownCommand(cmd, args[0])
}

func unknownCommand(cmd *cobra.Command, name string) error {
	if near := cmd.SuggestionsFor(name); len(near) > 0 {
		return fmt.Errorf("unknown command %q for %q: did you mean %s?", name, cmd.CommandPath(), joinList(near, "or"))
	}
	var names []string
	for _, sub := range cmd.Commands() {
		if sub.IsAvailableCommand() {
			names = append(names, sub.Name())
		}
	}
	known := joinList(names, "and")
	if !cmd.HasParent() {
		// The root's list leaves out the hidden commands and help, so it points to the help.
		known += ". Run \"kubehenge --help\" for what each does"
	}
	return fmt.Errorf("unknown command %q for %q: its commands are %s", name, cmd.CommandPath(), known)
}

// joinList joins names as "a, b and c", with conjunction in place of "and".
func joinList(names []string, conjunction string) string {
	last := len(names) - 1
	if last <= 0 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " " + conjunction + " " + names[last]
}

// noArgs refuses arguments to a command that takes none. Cobra's own check calls an argument an
// unknown command, which it is only for a command with commands of its own.
func noArgs(cmd *cobra.Command, args []string) error {
	switch {
	case len(args) == 0:
		return nil
	case cmd.HasAvailableSubCommands():
		return unknownCommand(cmd, args[0])
	}
	return usageError(cmd, fmt.Sprintf("%s takes no arguments, not %s", cmd.CommandPath(), quoted(args)))
}

// usageError is a refusal of the arguments, with the command's usage line under it.
func usageError(cmd *cobra.Command, message string) error {
	return fmt.Errorf("%s\nUsage: %s", message, cmd.UseLine())
}

// argsSay runs check and, when it refuses the arguments, says what the command takes in place of
// cobra's count of them.
func argsSay(check cobra.PositionalArgs, want string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if check(cmd, args) == nil {
			return nil
		}
		if len(args) == 0 {
			return usageError(cmd, want)
		}
		return usageError(cmd, fmt.Sprintf("%s, not %s", want, quoted(args)))
	}
}

func quoted(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = strconv.Quote(a)
	}
	return strings.Join(q, " ")
}
