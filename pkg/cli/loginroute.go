package cli

import (
	"errors"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// errNotLoggedIn is the error of a command that needs the login when none is on file.
var errNotLoggedIn = errors.New(notLoggedIn)

// flagGiven tells whether the command line set any flag, the persistent ones included.
func flagGiven(cmd *cobra.Command) bool {
	given := false
	cmd.Flags().Visit(func(*pflag.Flag) { given = true })
	return given
}

// viaLogin returns the client for the login on file when the command is to go through the
// interface, as the commands do that the interface offers too. The interface then applies the same
// rights and guards as its pages. The client is nil with no login, and when one of the direct flags
// is set, which the interface has no counterpart for: the command then takes its direct way, with
// the token or kubeconfig it always took. A damaged login is an error.
func viaLogin(cmd *cobra.Command, direct ...string) (*interfaceClient, error) {
	for _, name := range direct {
		if cmd.Flags().Changed(name) {
			return nil, nil //nolint:nilnil // nil is the direct way
		}
	}
	c, err := openInterface(cmd.Context())
	if errors.Is(err, errNotLoggedIn) {
		return nil, nil //nolint:nilnil // nil is the direct way
	}
	return c, err
}
