package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

// settingsGetCommand prints the whole settings object as the interface's settings API returns it,
// with the secrets it masks still masked.
func (o *applianceOptions) settingsGetCommand() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "get",
		Short: "Print every management setting as the interface's settings API returns it",
		Long: `Print the whole settings object, nested settings included, as YAML or JSON. A secret the interface
masks, such as the proxy's password, stays masked. Edit the output and send it back with
"appliance settings apply -f".`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "yaml" && output != "json" {
				return fmt.Errorf("--output is yaml or json, not %q", output)
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				_, raw, err := savedSettings(ctx, s)
				if err != nil {
					return err
				}
				if output == "json" {
					return printJSON(cmd, raw)
				}
				out, err := yaml.JSONToYAML(raw)
				if err != nil {
					return fmt.Errorf("the interface's settings: %w", err)
				}
				if _, err = cmd.OutOrStdout().Write(out); err != nil {
					return fmt.Errorf("writing the settings: %w", err)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "yaml", "yaml or json")
	return cmd
}

// settingsApplyCommand sends a whole settings object back through the route the interface saves with.
func (o *applianceOptions) settingsApplyCommand() *cobra.Command {
	var file, passphraseFile string
	var dryRun, addRoots bool
	cmd := &cobra.Command{
		Use:   "apply -f FILE",
		Short: "Save a whole settings file and apply it to the management cluster",
		Long: `Save the settings in a YAML or JSON file, as "appliance settings get" prints them, and apply them to
the management cluster, as Setup does. -f - reads standard input. The checks are Setup's. A masked secret
left as it was printed keeps its saved value. --dry-run prints which fields differ from the saved
settings and sends nothing. A file equal to the saved settings changes nothing. A passphrase the
appliance requires comes from --passphrase-file or KUBEHENGE_PASSPHRASE.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return errors.New("give the settings file with -f, or - for standard input")
			}
			want, err := readSettingsFile(cmd, file)
			if err != nil {
				return err
			}
			change := settingsChange{addRoots: addRoots}
			if change.passphrase, err = secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE"); err != nil {
				return err
			}
			change.edits = []func(*appliance.Settings){func(s *appliance.Settings) {
				// The bundle is derived from the site CA, so one printed for an earlier site CA goes.
				if want.SiteCA != s.SiteCA {
					want.SiteBundle = ""
				}
				*s = *want
			}}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				return applySettingsFile(ctx, cmd, s, want, dryRun, &change)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&file, "file", "f", "", "the settings file, - for standard input")
	f.BoolVar(&dryRun, "dry-run", false, "print which fields differ from the saved settings and change nothing")
	f.StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	f.BoolVar(&addRoots, "add-missing-roots", false, "add the roots the hosts present that the site CA lacks, and apply again")
	return cmd
}

// applySettingsFile saves the file's settings when they differ from the saved ones, or only lists
// the differences for a dry run.
func applySettingsFile(ctx context.Context, cmd *cobra.Command, s *applianceSession, want *appliance.Settings, dryRun bool, change *settingsChange) error {
	saved, _, err := savedSettings(ctx, s)
	if err != nil {
		return err
	}
	diff, err := settingsDiff(saved, want)
	if err != nil {
		return err
	}
	switch {
	case len(diff) == 0:
		return say(cmd, "No changes")
	case dryRun:
		return say(cmd, "Would change, nothing is changed:\n"+strings.Join(diff, "\n"))
	}
	return change.applyAndSay(ctx, cmd, s)
}

// readSettingsFile reads settings as YAML or JSON, refusing a field the settings do not have.
func readSettingsFile(cmd *cobra.Command, file string) (*appliance.Settings, error) {
	var raw []byte
	var err error
	if file == "-" {
		raw, err = io.ReadAll(cmd.InOrStdin())
	} else {
		raw, err = readNamedFile(file)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the settings: %w", err)
	}
	var s appliance.Settings
	if err = yaml.UnmarshalStrict(raw, &s); err != nil {
		return nil, fmt.Errorf("the settings in %s: %w", file, err)
	}
	return &s, nil
}

// settingsDiff lists, by field path, what a settings file changes in the saved settings.
func settingsDiff(saved, want *appliance.Settings) ([]string, error) {
	a, err := settingsTree(saved)
	if err != nil {
		return nil, err
	}
	b, err := settingsTree(want)
	if err != nil {
		return nil, err
	}
	var out []string
	diffTree("", a, b, &out)
	return out, nil
}

func settingsTree(s *appliance.Settings) (any, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("the settings: %w", err)
	}
	var tree any
	if err = json.Unmarshal(raw, &tree); err != nil {
		return nil, fmt.Errorf("the settings: %w", err)
	}
	return tree, nil
}

// diffTree walks two decoded objects together and lines the fields that differ. A list is one value.
func diffTree(path string, a, b any, out *[]string) {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := slices.Sorted(maps.Keys(am))
		for k := range bm {
			if _, found := am[k]; !found {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range slices.Compact(keys) {
			diffTree(strings.TrimPrefix(path+"."+k, "."), am[k], bm[k], out)
		}
		return
	}
	if reflect.DeepEqual(a, b) {
		return
	}
	*out = append(*out, fmt.Sprintf("%s: %s -> %s", path, treeText(a), treeText(b)))
}

func treeText(v any) string {
	if v == nil {
		return "unset"
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSpace(buf.String())
}
