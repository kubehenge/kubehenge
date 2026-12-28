package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/mcpbridge"
)

// newMCPCommand is the bundle's mcp command, and what only the signed-in command line can do.
func newMCPCommand() *cobra.Command {
	cmd := mcpbridge.NewCommand()
	cmd.AddCommand(newMCPRemoveCommand())
	return cmd
}

func newMCPRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove NAME",
		Short: "Remove an assistant",
		Long: `Remove an assistant, as Remove on the Assistants page does: it cannot connect any more. NAME is
its name or id there. It takes the sign-in of kubehenge login. Run on the assistant's own
computer, it deletes the sign-in kept there too.`,
		Example: `  kubehenge mcp remove "Claude Code on laptop"`,
		Args:    argsSay(cobra.ExactArgs(1), "give the assistant's name or id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := openInterface(cmd.Context())
			if err != nil {
				return err
			}
			return removeAssistant(cmd, c, args[0])
		},
	}
}

type listedGrant struct {
	assist.Grant

	ClientID string `json:"clientId"`
}

func removeAssistant(cmd *cobra.Command, c *interfaceClient, name string) error {
	var list struct {
		Grants []listedGrant `json:"grants"`
		Key    bool          `json:"key"`
		Why    string        `json:"why"`
	}
	if _, err := c.call(cmd.Context(), http.MethodGet, "/api/assistants?keepNotice", nil, &list); err != nil {
		return err
	}
	var found []*listedGrant
	all := make([]string, 0, len(list.Grants))
	for i := range list.Grants {
		g := &list.Grants[i]
		all = append(all, fmt.Sprintf("%s (id %s, of %s)", g.Name, g.ID, g.Person))
		if g.ID == name || g.Name == name {
			found = append(found, g)
		}
	}
	if len(found) != 1 {
		if len(all) == 0 && !list.Key && list.Why != "" {
			return fmt.Errorf("no assistant %q is listed: %s", name, list.Why)
		}
		if len(all) == 0 {
			return fmt.Errorf("no assistant %q: there is none", name)
		}
		return fmt.Errorf("%q names no single assistant: give the id of one of %s", name, strings.Join(all, ", "))
	}
	g := found[0]
	if _, err := c.call(cmd.Context(), http.MethodDelete, "/api/assistants/"+url.PathEscape(g.ID), nil, nil); err != nil {
		return err
	}
	said := "Removed " + g.Name + ". It cannot connect any more."
	if slices.ContainsFunc(assist.Actions, func(a assist.Action) bool {
		return a.Category == assist.Secrets && g.State(a.Name) == assist.On
	}) {
		said += " A kubeconfig it fetched keeps working."
	}
	if err := say(cmd, said); err != nil || g.ClientID == "" {
		return err
	}
	return forgetSignIn(cmd, g.ClientID)
}

func forgetSignIn(cmd *cobra.Command, clientID string) error {
	path, held, err := mcpbridge.ForgetSignIn(cmd.Context(), clientID)
	switch {
	case err != nil:
		cmd.PrintErrf("Warning: delete %s yourself, its sign-in may still be there: %v\n", path, err)
	case held:
		return say(cmd, "Its sign-in on this computer is deleted.")
	}
	return nil
}
