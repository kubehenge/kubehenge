package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func (o *clusterOptions) credentialCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "credential",
		Short: "List, set and delete a cluster's typed credentials: backup, dns01, gitops and the others",
		Long: `List, set and delete the credentials a cluster keeps for what reaches outside it: a backup target's
keys, a DNS provider's token, a repository's token and the others. The values are write-only: the
interface shows who set a credential and when, never what it holds. Setting one replaces it as a
whole, and the controller takes the new values within ten minutes. Changing one needs Sys.Modify on
the cluster's pool.`,
	}
	cmd.AddCommand(o.credentialListCommand(), o.credentialSetCommand(), o.credentialDeleteCommand())
	return cmd
}

func (o *clusterOptions) credentialListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   listClusterUse,
		Short: "List a cluster's credentials and who set each",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			t := table(cmd)
			for _, p := range provisioner.CredentialPurposes() {
				if p.ApplianceOnly {
					continue
				}
				raw, err := o.call(cmd.Context(), http.MethodGet, path+"/credentials/"+url.PathEscape(p.Name), nil)
				if err != nil {
					return err
				}
				var v struct {
					Set   bool      `json:"set"`
					SetBy string    `json:"setBy"`
					SetAt time.Time `json:"setAt"`
				}
				if err := json.Unmarshal(raw, &v); err != nil {
					return fmt.Errorf("the interface's answer: %w", err)
				}
				if !v.Set {
					row(t, p.Name, "not set")
					continue
				}
				row(t, p.Name, fmt.Sprintf("set by %s %s", v.SetBy, v.SetAt.UTC().Format(time.RFC3339)))
			}
			return flush(t)
		},
	}
	o.namespaceFlag(cmd.Flags())
	return cmd
}

func (o *clusterOptions) credentialSetCommand() *cobra.Command {
	var files []string
	cmd := &cobra.Command{
		Use:   "set NAME PURPOSE --from-file [KEY=]FILE",
		Short: "Set or replace a cluster's credential, reading each value from a file or standard input",
		Long: `Set or replace a cluster's credential as a whole. Each value comes from a file, or from standard
input where the file is -, never from a flag. KEY names the value. It may be left out for a purpose
that holds one value. The purposes and their keys: backup holds accessKeyID and secretAccessKey,
dns01 token, gitops username and password, oidc-client clientSecret, bgp password. The interface
checks the values.`,
		Example: `  kubehenge cluster credential set web dns01 --from-file token.txt
  kubehenge cluster credential set web backup --from-file accessKeyID=id.txt --from-file secretAccessKey=-`,
		Args: argsSay(cobra.ExactArgs(2), "give the cluster's name and the credential's purpose"),
		RunE: func(cmd *cobra.Command, args []string) error {
			values, err := credentialValues(cmd.InOrStdin(), args[1], files)
			if err != nil {
				return err
			}
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if _, err := o.call(cmd.Context(), http.MethodPut, path+"/credentials/"+url.PathEscape(args[1]), map[string]any{valuesField: values}); err != nil {
				return err
			}
			return say(cmd, fmt.Sprintf("%s credential of %s is set", args[1], args[0]))
		},
	}
	cmd.Flags().StringArrayVar(&files, "from-file", nil, "a value as [KEY=]FILE, with - for standard input, repeated for more values")
	o.namespaceFlag(cmd.Flags())
	return cmd
}

func (o *clusterOptions) credentialDeleteCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete NAME PURPOSE",
		Short: "Delete a cluster's credential",
		Args:  argsSay(cobra.ExactArgs(2), "give the cluster's name and the credential's purpose"),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if _, err := o.call(cmd.Context(), http.MethodDelete, path+"/credentials/"+url.PathEscape(args[1]), nil); err != nil {
				return err
			}
			return say(cmd, fmt.Sprintf("%s credential of %s is deleted", args[1], args[0]))
		},
	}
	o.namespaceFlag(cmd.Flags())
	return cmd
}

// valuesField names a credential's values in a request.
const valuesField = "values"

// credentialValues reads the values of the --from-file flags. A flag without a KEY is the value of
// the only key a known purpose holds.
func credentialValues(stdin io.Reader, purpose string, specs []string) (map[string]string, error) {
	if len(specs) == 0 {
		return nil, errors.New("give each value with --from-file [KEY=]FILE")
	}
	values := map[string]string{}
	usedStdin := false
	for _, spec := range specs {
		key, file, named := strings.Cut(spec, "=")
		if !named {
			key, file = "", spec
			if p, ok := provisioner.CredentialPurposeNamed(purpose); ok && len(p.Keys) == 1 {
				key = p.Keys[0]
			}
		}
		if key == "" {
			return nil, fmt.Errorf("--from-file %q: give KEY=FILE, as %s holds more than one value or none the CLI knows", spec, purpose)
		}
		var raw []byte
		var err error
		if file == "-" {
			if usedStdin {
				return nil, errors.New("only one value can come from standard input")
			}
			usedStdin = true
			if raw, err = io.ReadAll(stdin); err != nil {
				return nil, fmt.Errorf("reading standard input: %w", err)
			}
		} else if raw, err = readNamedFile(file); err != nil {
			return nil, err
		}
		values[key] = string(trimNewline(raw))
	}
	return values, nil
}
