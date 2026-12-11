package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

// apiTokensAnswer is the interface's list of the signed-in user's own Proxmox VE API tokens.
type apiTokensAnswer struct {
	User     string        `json:"user"`
	ReadOnly string        `json:"readOnly"`
	Tokens   []apiTokenRow `json:"tokens"`
}

type apiTokenRow struct {
	Name    string    `json:"name"`
	Comment string    `json:"comment"`
	Expires time.Time `json:"expires"`
	PrivSep bool      `json:"privsep"`
}

const tokenCommandName = "token"

// defaultTokenDays is how long a token lasts unless told otherwise, as in the interface.
const defaultTokenDays = 365

func newTokenCommand() *cobra.Command {
	o := &applianceOptions{}
	cmd := &cobra.Command{
		Use:   tokenCommandName,
		Short: "List, create and revoke your own Proxmox VE API tokens",
		Long: `List, create and revoke the Proxmox VE API tokens of the user "kubehenge login" signed in, as the
interface's API tokens page does. Proxmox VE refuses token management to a login made with a token.`,
	}
	cmd.AddCommand(o.tokenListCommand(), o.tokenCreateCommand(), o.tokenRevokeCommand())
	return cmd
}

func (o *applianceOptions) tokenListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List your API tokens",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v apiTokensAnswer
				if err := o.get(ctx, cmd, s, "/api/tokens", &v); err != nil {
					return err
				}
				if v.ReadOnly != "" {
					return fmt.Errorf("%s", v.ReadOnly)
				}
				if len(v.Tokens) == 0 {
					return say(cmd, "No API tokens")
				}
				t := table(cmd)
				row(t, "NAME", "EXPIRES", "PRIVILEGES", "COMMENT")
				for _, k := range v.Tokens {
					expires, privileges := "never", "the user's"
					if !k.Expires.IsZero() {
						expires = k.Expires.UTC().Format(time.DateOnly)
					}
					if k.PrivSep {
						privileges = "separate"
					}
					row(t, k.Name, expires, privileges, k.Comment)
				}
				return flush(t)
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}

func (o *applianceOptions) tokenCreateCommand() *cobra.Command {
	var comment string
	var days int
	var same bool
	cmd := &cobra.Command{
		Use:   "create NAME",
		Short: "Create an API token and show its secret once",
		Long: `Create an API token for the signed-in user and show its secret once. By default the token has
separate privileges: it holds none until Proxmox VE grants it some. --same-privileges gives it the user's.
The default output is a login line to copy. Scripts use -o json, which carries the id and the secret.`,
		Args: argsSay(cobra.ExactArgs(1), "give the token's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				body := map[string]any{"name": args[0], "comment": comment, "expireDays": days, "privsep": !same}
				var v struct {
					ID     string `json:"id"`
					Secret string `json:"secret"`
				}
				raw, err := s.call(ctx, http.MethodPost, "/api/tokens", body, &v)
				if err != nil {
					return err
				}
				if o.output != "" {
					return printAnswer(cmd, raw, o.output)
				}
				if err := say(cmd, "Created "+v.ID+". The secret shows once."); err != nil {
					return err
				}
				return say(cmd, fmt.Sprintf("KUBEHENGE_PROXMOX_TOKEN='%s=%s' kubehenge login %s", v.ID, v.Secret, s.login.URL))
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&comment, "comment", "", "a note on what the token is for")
	f.IntVar(&days, "expire-days", defaultTokenDays, "days until the token expires, 0 for never")
	f.BoolVar(&same, "same-privileges", false, "give the token the user's privileges, not separate ones")
	o.outputFlag(cmd)
	return cmd
}

func (o *applianceOptions) tokenRevokeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke NAME",
		Short: "Revoke an API token",
		Args:  argsSay(cobra.ExactArgs(1), "give the token's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodDelete, "/api/tokens/"+url.PathEscape(args[0]), nil, nil); err != nil {
					return err
				}
				return say(cmd, "Revoked "+args[0])
			})
		},
	}
}
