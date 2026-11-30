package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/installer"
)

// What the install command takes from the machine. Tests stand in for it.
var (
	isTerminal     = func(f *os.File) bool { return term.IsTerminal(f.Fd()) }
	openFile       = func(name string) (io.ReadCloser, error) { return os.Open(name) } //nolint:gosec // the one file opened is the controlling terminal.
	executeInstall = installer.Execute
)

// newInstallCommand installs the appliance on this Proxmox VE node, with a full-screen installer
// on a terminal and one line per step without.
func newInstallCommand() *cobra.Command {
	var cfg installer.Config
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install the appliance on this Proxmox VE node",
		Long: `Run as root in a Proxmox VE node's shell. It creates the appliance's container on this node and
asks only what it cannot find out. A plain install needs no flags.

The Upgrade and Certificate options change an appliance that is installed. --cert serves your own certificate.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			openTerminal := func() (io.ReadCloser, error) { return openFile("/dev/tty") }
			in, interactive, closeIn := questionInput(cmd.InOrStdin(), isTerminal(os.Stdin), isTerminal(os.Stdout), openTerminal)
			defer closeIn()
			return executeInstall(cmd.Context(), &cfg, in, cmd.OutOrStdout(), interactive)
		},
	}
	installer.BindFlags(cmd.Flags(), &cfg)
	cmd.SetUsageFunc(func(c *cobra.Command) error {
		_, err := fmt.Fprintf(c.OutOrStderr(), "Usage:\n  %s [flags]\n\n%s", c.CommandPath(), installer.FlagUsages(c.LocalFlags()))
		if err != nil {
			return fmt.Errorf("print the usage: %w", err)
		}
		return nil
	})
	return cmd
}

// questionInput returns where the installer's questions are asked and whether it can ask them.
// With the script piped into sh, standard input is the pipe, so the questions go to the
// controlling terminal when the output is one.
func questionInput(stdin io.Reader, stdinTerminal, stdoutTerminal bool, openTerminal func() (io.ReadCloser, error)) (io.Reader, bool, func()) {
	switch {
	case !stdoutTerminal:
		return stdin, false, func() {}
	case stdinTerminal:
		return stdin, true, func() {}
	}
	tty, err := openTerminal()
	if err != nil {
		return stdin, false, func() {}
	}
	return tty, true, func() { _ = tty.Close() }
}
