package cli

import (
	"cmp"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/signature"
)

const (
	pluginWord      = "plugin"
	removeNameUse   = "remove NAME"
	pluginFile      = "plugin.yaml"
	officialUsage   = "check as one of Kubehenge's official plugins, which may use the names kubehenge. and the sections pins and provider"
	pluginFileUsage = "give at most one plugin file, else " + pluginFile + " is read"
)

func newPluginCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   pluginWord,
		Short: "Install plugins, manage their versions, and write, check and sign plugin files",
		Long: `Install plugins from outside, see and choose the versions plugins run, through the management
cluster's API (KUBECONFIG), and write, check and sign plugin files. A plugin file is one YAML file,
signed with its publisher's key.`,
	}
	cmd.AddCommand(newPluginNewCommand(), newPluginCheckCommand(), newPluginSignCommand())
	cmd.AddCommand(newPluginStateCommands()...)
	cmd.AddCommand(newPluginExportCommand(), newPluginIndexCommand(), newPluginInstallCommand(), newPluginRemoveCommand(), newPluginTryCommand())
	return cmd
}

func newPluginNewCommand() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "new PUBLISHER.NAME",
		Short: "Write a plugin file to start from",
		Args:  argsSay(cobra.ExactArgs(1), "give the plugin's name, such as acme.podview"),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := plugin.New(args[0])
			if err != nil {
				return err //nolint:wrapcheck // names the field
			}
			f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, signatureMode) //nolint:gosec // the file the user names, public
			if errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("%s exists already: name another file with --file", file)
			}
			if err != nil {
				return fmt.Errorf("the plugin file: %w", err)
			}
			_, err = f.Write(raw)
			if err = errors.Join(err, f.Close()); err != nil {
				return fmt.Errorf("the plugin file: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "wrote", file)
			return wrapPrint(err)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", pluginFile, "the file to write, which must not exist")
	return cmd
}

func publisher(cmd *cobra.Command) plugin.Publisher {
	if cmd.Flags().Lookup("official").Value.String() == "true" {
		return plugin.Official
	}
	return plugin.Outside
}

type checkedFile struct {
	name string
	raw  []byte
	file *plugin.File
}

func checkPluginFile(cmd *cobra.Command, args []string) (checkedFile, error) {
	c := checkedFile{name: pluginFile}
	if len(args) > 0 {
		c.name = args[0]
	}
	var err error
	c.raw, err = os.ReadFile(c.name)
	if errors.Is(err, fs.ErrNotExist) {
		return c, fmt.Errorf("there is no %s: write one with \"kubehenge plugin new\", or name your file", c.name)
	}
	if err != nil {
		return c, fmt.Errorf("the plugin file: %w", err)
	}
	var faults []plugin.Fault
	c.file, faults = plugin.Check(c.raw, publisher(cmd))
	return c, sayFaults(cmd, c.name, faults)
}

func sayFaults(cmd *cobra.Command, name string, faults []plugin.Fault) error {
	if len(faults) == 0 {
		return nil
	}
	for _, f := range faults {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), f.String()); err != nil {
			return wrapPrint(err)
		}
	}
	return fmt.Errorf("%s does not pass the check", name)
}

// sayReach prints what the page shown before an install says.
func sayReach(cmd *cobra.Command, found *plugin.Reach) error {
	if len(found.Unread) > 0 {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Warning: could not read %s. What it adds is not shown.\n", strings.Join(found.Unread, ", ")); err != nil {
			return wrapPrint(err)
		}
	}
	for _, line := range []struct {
		label string
		names []string
	}{
		{"Namespaces", found.Namespaces},
		{"Cluster-wide roles", found.Roles},
		{"Privileged or host access", found.Privileged},
		{"Downloads from", found.Hosts},
	} {
		names := line.names
		if len(found.Unread) > 0 {
			names = append(slices.Clip(names), "unknown for "+strings.Join(found.Unread, ", "))
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", line.label, cmp.Or(strings.Join(names, ", "), "none")); err != nil {
			return wrapPrint(err)
		}
	}
	_, err := fmt.Fprintln(cmd.OutOrStdout(), "Settings can change what a chart asks for.")
	return wrapPrint(err)
}

func newPluginCheckCommand() *cobra.Command {
	var offline bool
	cmd := &cobra.Command{
		Use:   "check [FILE]",
		Short: "Check a plugin file and render its charts",
		Long: `Check a plugin file, plugin.yaml unless FILE names another, and print each fault at its field.

Rendering the charts needs the network and helm: each chart is fetched by its digest, its settings
schema is checked and every image an add-on runs must carry a digest. --offline checks the file alone.`,
		Args: argsSay(cobra.MaximumNArgs(1), pluginFileUsage),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := checkPluginFile(cmd, args)
			if err != nil {
				return err
			}
			verdict := " passes the check of the file alone; its charts were not rendered"
			if !offline {
				if err = sayFaults(cmd, c.name, plugin.Render(cmd.Context(), c.file)); err != nil {
					return err
				}
				found := plugin.ReachOf(cmd.Context(), c.file, plugin.Via{})
				if err = sayReach(cmd, &found); err != nil {
					return err
				}
				verdict = " passes the check"
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), c.name+verdict)
			return wrapPrint(err)
		},
	}
	cmd.Flags().BoolVar(&offline, "offline", false, "check the file alone, without fetching or rendering its charts")
	cmd.Flags().Bool("official", false, officialUsage)
	return cmd
}

func newPluginSignCommand() *cobra.Command {
	var keyFile string
	cmd := &cobra.Command{
		Use:   "sign [FILE]",
		Short: "Check a plugin file and write its signature to <plugin.yaml>.sig",
		Long: `Check a plugin file, plugin.yaml unless FILE names another, as "kubehenge plugin check --offline"
does, write its signature beside it as <plugin.yaml>.sig and print the public key.

The private key is an Ed25519 seed in base64, read from --key-file, or from standard input with
--key-file -. "openssl rand -base64 -out plugin.key 32" makes one. Keep it secret.`,
		Args: argsSay(cobra.MaximumNArgs(1), pluginFileUsage),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := checkPluginFile(cmd, args)
			if err != nil {
				return err
			}
			var seed []byte
			if keyFile == "-" {
				seed, err = io.ReadAll(cmd.InOrStdin())
			} else {
				seed, err = os.ReadFile(keyFile) //nolint:gosec // the file the user names
			}
			if err != nil {
				return fmt.Errorf("the private key file: %w", err)
			}
			key, err := signature.PrivateKey(trimNewline(seed))
			if err != nil {
				return fmt.Errorf("--key-file: %w: make one with \"openssl rand -base64 -out plugin.key 32\"", err)
			}
			pub, ok := key.Public().(ed25519.PublicKey)
			if !ok {
				return errors.New("the private key has no Ed25519 public key")
			}
			if err = os.WriteFile(c.name+".sig", []byte(plugin.Sign(c.raw, key)+"\n"), signatureMode); err != nil { //nolint:gosec // a public signature, published beside the file
				return fmt.Errorf("the signature: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), base64.StdEncoding.EncodeToString(pub))
			return wrapPrint(err)
		},
	}
	cmd.Flags().StringVar(&keyFile, "key-file", "", "file holding the private key, or - for standard input")
	cmd.Flags().Bool("official", false, officialUsage)
	cobra.CheckErr(cmd.MarkFlagRequired("key-file"))
	return cmd
}
