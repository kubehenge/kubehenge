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

// directFlagKey is the annotation that holds the flag that sent a signed-in command the direct way.
const directFlagKey = "kubehenge.dev/direct-flag"

// directWay is the flag that sent a signed-in command the direct way, or empty when none did. It
// tells an error about a missing token or kubeconfig apart from one about a missing login.
type directWay string

func directOf(cmd *cobra.Command) directWay { return directWay(cmd.Annotations[directFlagKey]) }

func (d directWay) noToken() string {
	if d == "" {
		return "not signed in and no Proxmox VE API token: run kubehenge login <url>, or give a token, user@realm!name=secret, in --token-file or KUBEHENGE_PROXMOX_TOKEN"
	}
	return "--" + string(d) + " takes the direct way even when signed in, and that needs a Proxmox VE API token: give one, user@realm!name=secret, in --token-file or KUBEHENGE_PROXMOX_TOKEN, or leave out --" + string(d) + " to go through the interface"
}

func (d directWay) noKubeconfig() string {
	if d == "" {
		return "not signed in and no kubeconfig for the management cluster: run kubehenge login <url>, or set KUBECONFIG to its file, then run this again"
	}
	return "--" + string(d) + " takes the direct way even when signed in, and that needs a kubeconfig for the management cluster: set KUBECONFIG to its file, or leave out --" + string(d) + " to go through the interface"
}

// viaLogin returns the client for the login on file when the command is to go through the
// interface, as the commands do that the interface offers too. The interface then applies the same
// rights and guards as its pages. The client is nil with no login, and when one of the direct flags
// is set, which the interface has no counterpart for: the command then takes its direct way, with
// the token or kubeconfig it always took. A damaged login is an error.
func viaLogin(cmd *cobra.Command, direct ...string) (*interfaceClient, error) {
	for _, name := range direct {
		if cmd.Flags().Changed(name) {
			if _, err := readLogin(cmd.Context()); err == nil {
				if cmd.Annotations == nil {
					cmd.Annotations = map[string]string{}
				}
				cmd.Annotations[directFlagKey] = name
			}
			return nil, nil //nolint:nilnil // nil is the direct way
		}
	}
	c, err := openInterface(cmd.Context())
	if errors.Is(err, errNotLoggedIn) {
		return nil, nil //nolint:nilnil // nil is the direct way
	}
	return c, err
}
