package cli

import (
	"errors"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/kubehenge/kubehenge/pkg/mcpbridge"
)

// errNotLoggedIn is the error of a command that needs the login when none is on file.
var errNotLoggedIn = mcpbridge.ErrNotLoggedIn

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

// markDirect records that flag sent a signed-in command the direct way.
func markDirect(cmd *cobra.Command, flag string) {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[directFlagKey] = flag
}

func (d directWay) noToken() string {
	switch d {
	case "":
		return "Not signed in. Run kubehenge login URL, or give a Proxmox VE API token in --token-file or KUBEHENGE_PROXMOX_TOKEN."
	case "node":
		return "Building on several nodes at once needs a Proxmox VE API token. Give one in --token-file or KUBEHENGE_PROXMOX_TOKEN, or give one --node."
	}
	return "--" + string(d) + " needs a Proxmox VE API token. Give one in --token-file or KUBEHENGE_PROXMOX_TOKEN, or leave out --" + string(d) + "."
}

func (d directWay) noKubeconfig() string {
	if d == "" {
		return "Not signed in. Run kubehenge login URL, or set KUBECONFIG to the management cluster's kubeconfig."
	}
	return "--" + string(d) + " needs a kubeconfig. Set KUBECONFIG to the management cluster's kubeconfig, or leave out --" + string(d) + "."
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
				markDirect(cmd, name)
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
