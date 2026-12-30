package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// notificationSent is a notification target's last sending, as the interface answers it.
type notificationSent struct {
	Kind  string    `json:"kind"`
	At    time.Time `json:"at,omitzero"`
	Title string    `json:"title,omitempty"`
	Error string    `json:"error,omitempty"`
}

// notificationTargets names the targets by their credential's purpose.
var notificationTargets = map[string]string{"notify-webhook": "Webhook", "notify-ntfy": "ntfy", "notify-email": "Email"}

func (o *applianceOptions) notificationsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notifications",
		Short: "Show how each notification target's last send went",
		Long: `Show each notification target's last sending. The targets are set on the Administration page, or
as the Secrets kubehenge-notify-webhook, kubehenge-notify-ntfy and kubehenge-notify-email.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v []notificationSent
				if err := o.get(ctx, cmd, s, "/api/notifications", &v); err != nil {
					return err
				}
				return printSent(cmd, v)
			})
		},
	}
	o.outputFlag(cmd)
	cmd.AddCommand(o.testNotificationsCommand(), o.notificationTargetsCommand(), o.notificationSetCommand(), o.notificationDeleteCommand())
	return cmd
}

// targetPurpose is the credential purpose of a target named as the interface names it.
func targetPurpose(name string) (string, error) {
	purpose := "notify-" + strings.ToLower(name)
	if _, ok := notificationTargets[purpose]; !ok {
		return "", fmt.Errorf("%q is not a notification target. Give webhook, ntfy or email", name)
	}
	return purpose, nil
}

var targetArg = argsSay(cobra.ExactArgs(1), "give the target: webhook, ntfy or email")

func (o *applianceOptions) notificationTargetsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the notification targets and who set each",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				views := map[string]json.RawMessage{}
				t := table(cmd)
				for _, purpose := range slices.Sorted(maps.Keys(notificationTargets)) {
					var v struct {
						Set   bool      `json:"set"`
						SetBy string    `json:"setBy"`
						SetAt time.Time `json:"setAt"`
					}
					raw, err := s.call(ctx, http.MethodGet, "/api/credentials/"+purpose, nil, &v)
					if err != nil {
						return err
					}
					views[purpose] = raw
					if !v.Set {
						row(t, notificationTargets[purpose], "not set")
						continue
					}
					row(t, notificationTargets[purpose], fmt.Sprintf("set by %s %s", v.SetBy, v.SetAt.UTC().Format(time.RFC3339)))
				}
				if o.output != "" {
					raw, err := json.Marshal(views)
					if err != nil {
						return fmt.Errorf("the targets: %w", err)
					}
					return printAnswer(cmd, raw, o.output)
				}
				return flush(t)
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}

func (o *applianceOptions) notificationSetCommand() *cobra.Command {
	var url, server, from, to, username, tokenFile, passwordFile string
	var unencrypted bool
	cmd := &cobra.Command{
		Use:   "set TARGET",
		Short: "Set a notification target: webhook, ntfy or email",
		Long: `Set or replace a notification target as a whole. A webhook takes --url. ntfy takes --url and
optionally --token-file. Email takes --server, --from and --to, and optionally --username,
--password-file and --unencrypted. The interface checks the values.`,
		Args: targetArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			purpose, err := targetPurpose(args[0])
			if err != nil {
				return err
			}
			values := map[string]string{"url": url, "server": server, "from": from, "to": to, "username": username}
			for key, file := range map[string]string{"token": tokenFile, "password": passwordFile} {
				if file == "" {
					continue
				}
				raw, err := readNamedFile(file)
				if err != nil {
					return err
				}
				values[key] = string(trimNewline(raw))
			}
			if unencrypted {
				values["unencrypted"] = "true"
			}
			maps.DeleteFunc(values, func(_, v string) bool { return v == "" })
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodPut, "/api/credentials/"+purpose, map[string]any{valuesField: values}, nil); err != nil {
					return err
				}
				return say(cmd, notificationTargets[purpose]+" is set")
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&url, "url", "", "the webhook's or ntfy topic's address")
	f.StringVar(&tokenFile, "token-file", "", "file holding the ntfy access token")
	f.StringVar(&server, "server", "", "the mail server, as host:port")
	f.StringVar(&from, "from", "", "the sender's address")
	f.StringVar(&to, "to", "", "the recipient's address")
	f.StringVar(&username, "username", "", "the mail server's user name")
	f.StringVar(&passwordFile, "password-file", "", "file holding the mail server's password")
	f.BoolVar(&unencrypted, "unencrypted", false,
		"send without encryption where the server offers none. Strongly discouraged: password and mail can be read on the network")
	return cmd
}

func (o *applianceOptions) notificationDeleteCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "delete TARGET",
		Short: "Delete a notification target",
		Args:  targetArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			purpose, err := targetPurpose(args[0])
			if err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if _, err := s.call(ctx, http.MethodDelete, "/api/credentials/"+purpose, nil, nil); err != nil {
					return err
				}
				return say(cmd, notificationTargets[purpose]+" is deleted")
			})
		},
	}
}

func (o *applianceOptions) testNotificationsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Send a test notification to every target and show how each took it",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				raw, err := s.call(ctx, http.MethodPost, "/api/notifications/test", nil, nil)
				if err != nil {
					return err
				}
				if o.output != "" {
					return printAnswer(cmd, raw, o.output)
				}
				var v []notificationSent
				if err := json.Unmarshal(raw, &v); err != nil {
					return fmt.Errorf("the interface's answer: %w", err)
				}
				if err := printSent(cmd, v); err != nil {
					return err
				}
				for _, sent := range v {
					if sent.Error != "" {
						return fmt.Errorf("%s did not take the test", notificationTargets[sent.Kind])
					}
				}
				return nil
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}

func printSent(cmd *cobra.Command, list []notificationSent) error {
	t := table(cmd)
	for _, sent := range list {
		name := notificationTargets[sent.Kind]
		switch {
		case sent.At.IsZero():
			row(t, name, "nothing sent")
		case sent.Error != "":
			row(t, name, fmt.Sprintf("failed %s: %s (%s)", sent.At.UTC().Format(time.RFC3339), sent.Title, sent.Error))
		default:
			row(t, name, fmt.Sprintf("sent %s: %s", sent.At.UTC().Format(time.RFC3339), sent.Title))
		}
	}
	return flush(t)
}
