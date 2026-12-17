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
	return root
}

type helpRefusalKey struct{}

func Execute(ctx context.Context, root *cobra.Command) error {
	// A command that never sets controller-runtime's logger would get its "SetLogger was never
	// called" notice, with a stack trace, on stderr once the process is 30 seconds old.
	setControllerLogger(logr.Discard())
	var refused error
	cmd, err := root.ExecuteContextC(context.WithValue(ctx, helpRefusalKey{}, &refused))
	if err == nil {
		err = refused
	}
	return sayRequiredFlags(cmd, err)
}

var requiredFlags = regexp.MustCompile(`^required flag\(s\) (.+) not set$`)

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

var internalCommands = []string{"controller", "csi-proxy", "manifests", "update", "wait", "backup-store"}

const (
	startGroup  = "start"
	manageGroup = "manage"
)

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

const boolHint = "[=true|false]"

var flagLine = regexp.MustCompile(`^( {2,6}(?:-\w, )?--\S+(?: \S+)?) {2,}(\S.*)$`)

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

func outputFlag(f *pflag.FlagSet, target *string, usage string) {
	f.VarP(outputValue{target}, "output", "o", usage)
}

const flagGap = 3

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

func fallbackURLs(f *pflag.FlagSet) []string {
	urls, _ := f.GetStringSlice("proxmox-fallback-urls")
	return urls
}

const suggestionDistance = 2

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
		known += ". Run \"kubehenge --help\" for what each does"
	}
	return fmt.Errorf("unknown command %q for %q: its commands are %s", name, cmd.CommandPath(), known)
}

func joinList(names []string, conjunction string) string {
	last := len(names) - 1
	if last <= 0 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " " + conjunction + " " + names[last]
}

func noArgs(cmd *cobra.Command, args []string) error {
	switch {
	case len(args) == 0:
		return nil
	case cmd.HasAvailableSubCommands():
		return unknownCommand(cmd, args[0])
	}
	return usageError(cmd, fmt.Sprintf("%s takes no arguments, not %s", cmd.CommandPath(), quoted(args)))
}

func usageError(cmd *cobra.Command, message string) error {
	return fmt.Errorf("%s\nUsage: %s", message, cmd.UseLine())
}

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
