// Package mcpbridge connects an AI assistant over stdio to the appliance.
package mcpbridge

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/release"
)

func NewRoot() *cobra.Command {
	root := &cobra.Command{Use: "kubehenge", Version: release.Version, SilenceUsage: true, SilenceErrors: true}
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w: see \"%s --help\"", err, cmd.CommandPath())
	})
	root.AddCommand(NewCommand())
	return root
}
