package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestRootHelpListsOnlyWhatAdministratorsRun(t *testing.T) {
	t.Parallel()
	out, err := run(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range internalCommands {
		if strings.Contains(out, "\n  "+name+" ") {
			t.Errorf("the help lists %q, which only Kubehenge's own pods run:\n%s", name, out)
		}
	}
	for _, name := range []string{"appliance", "cluster", "install", "release", "serve", "template"} {
		if !strings.Contains(out, "\n  "+name+" ") {
			t.Errorf("the help leaves out %q:\n%s", name, out)
		}
	}
}

func TestHiddenCommandsStillHaveHelp(t *testing.T) {
	t.Parallel()
	for _, name := range internalCommands {
		out, err := run(t, name, "--help")
		if err != nil || !strings.Contains(out, "kubehenge "+name) {
			t.Errorf("%s --help: %v\n%s", name, err, out)
		}
	}
}

func TestClusterCreateHelpGivesExamplesAndTheWizardsYAML(t *testing.T) {
	t.Parallel()
	out, err := run(t, "cluster", "create", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Examples:", "kubehenge cluster create -f web.yaml", `"Copy as YAML"`} {
		if !strings.Contains(out, want) {
			t.Errorf("cluster create --help lacks %q:\n%s", want, out)
		}
	}
}

func TestHelpListsSwitchesWithoutTheirValues(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"cluster", "delete", "--help"}, {"--help"}, {"serve", "--help"}} {
		out, err := run(t, args...)
		if err != nil || strings.Contains(out, "[=true|false]") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	out, err := run(t, "cluster", "delete", "--help")
	if err != nil || !strings.Contains(out, "      --yes   ") || !strings.Contains(out, "  -h, --help   ") {
		t.Errorf("cluster delete --help: %v\n%s", err, out)
	}
}

func TestCompletionIsDescribedInKubehengesWords(t *testing.T) {
	t.Parallel()
	out, err := run(t, "--help")
	if err != nil || strings.Contains(out, "Generate the autocompletion script") || !strings.Contains(out, "Print a completion script for your shell") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestReleaseHelpLeavesOutTheMaintainersCommands(t *testing.T) {
	t.Parallel()
	out, err := run(t, "release", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"keygen", "sign", "index", "renew", "pins"} {
		if strings.Contains(out, "\n  "+name+" ") {
			t.Errorf("the help lists %q:\n%s", name, out)
		}
	}
	for _, name := range []string{"pin", "unpin"} {
		if !strings.Contains(out, "\n  "+name+" ") {
			t.Errorf("the help leaves out %q:\n%s", name, out)
		}
	}
	if out, err = run(t, "release", "keygen", "--help"); err != nil || !strings.Contains(out, "kubehenge release keygen") {
		t.Errorf("keygen --help: %v\n%s", err, out)
	}
}

func TestWrongArgumentsSayWhatTheCommandTakes(t *testing.T) {
	t.Parallel()
	_, err := run(t, "charts")
	if err == nil || !strings.Contains(err.Error(), "give the values file") || !strings.Contains(err.Error(), "Usage: kubehenge charts VALUES") {
		t.Errorf("charts: %v", err)
	}
	_, err = run(t, "install", "now")
	if err == nil || !strings.Contains(err.Error(), "takes no arguments") || !strings.Contains(err.Error(), "Usage: kubehenge install") {
		t.Errorf("install: %v", err)
	}
}

func TestLoginRefusesAnAddressBeforeTheCredentials(t *testing.T) {
	t.Parallel()
	_, err := run(t, "login", "not a url")
	if err == nil || !strings.Contains(err.Error(), "is not an address") {
		t.Errorf("login: %v", err)
	}
}

func TestMissingFlagsAreRefusedAsTheCommandsOwnAre(t *testing.T) {
	t.Parallel()
	_, err := run(t, "template", "create", "talos")
	if err == nil || err.Error() != "--node is required: see \"kubehenge template create --help\"" {
		t.Errorf("template create: %v", err)
	}
}

func TestEveryUsageLineNamesItsPlaceholdersInCapitals(t *testing.T) {
	t.Parallel()
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if strings.ContainsAny(cmd.Use, "<>") {
			t.Errorf("%q writes a placeholder in angle brackets, which are for capitals", cmd.CommandPath()+" "+cmd.Use)
		}
		if strings.Contains(cmd.Use, "CLUSTER") {
			t.Errorf("%q names the cluster CLUSTER, not NAME", cmd.CommandPath()+" "+cmd.Use)
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(NewRoot())
}
