// Package mcpbridge connects an AI assistant over stdio to the appliance. It is light, so that the
// MCP bundle's program stays small.
package mcpbridge

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/release"
)

// NewRoot is the root of the MCP bundle's program: kubehenge with its mcp command alone.
func NewRoot() *cobra.Command {
	root := &cobra.Command{Use: "kubehenge", Version: release.Version, SilenceUsage: true, SilenceErrors: true}
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w: see \"%s --help\"", err, cmd.CommandPath())
	})
	root.AddCommand(NewCommand())
	return root
}
