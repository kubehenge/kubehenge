package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func readJSON[T any](t *testing.T, data []byte, err error) T {
	t.Helper()
	var v T
	if err == nil {
		err = json.Unmarshal(data, &v)
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type registryPackage struct {
	Identifier, Version string
	SHA256              string `json:"fileSha256"`
}

func TestTheRegistryEntry(t *testing.T) {
	t.Parallel()
	const version, bundle = "1.2.3", "kubehenge-cli_1.2.3_all.mcpb"
	hash := strings.Repeat("ab", 32)
	sums := filepath.Join(t.TempDir(), "SHA256SUMS")
	if err := os.WriteFile(sums, []byte(strings.Repeat("cd", 32)+"  other.tar.gz\n"+hash+"  "+bundle+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "sh", "../../scripts/registry-entry.sh", version, filepath.ToSlash(sums)).Output() //nolint:gosec // the test's own file
	entry := readJSON[map[string]any](t, out, err)

	data, err := os.ReadFile("testdata/server.schema.json")
	schema := readJSON[*jsonschema.Schema](t, data, err)
	if entry["$schema"] != schema.ID {
		t.Errorf("the entry names the schema %v, testdata holds %s", entry["$schema"], schema.ID)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if invalid := resolved.Validate(entry); invalid != nil {
		t.Error(invalid)
	}

	data, err = os.ReadFile("../../appliance/mcpb/manifest.json")
	manifest := readJSON[struct{ Name, Description string }](t, data, err)
	pkg := readJSON[struct{ Packages []registryPackage }](t, out, nil).Packages[0]
	for _, c := range [][2]any{
		{entry["name"], "dev.kubehenge/" + manifest.Name},
		{entry["description"], manifest.Description},
		{entry["version"], version},
		{pkg.Version, version},
		{pkg.SHA256, hash},
		{pkg.Identifier, "https://github.com/kubehenge/kubehenge/releases/download/v" + version + "/" + bundle},
	} {
		if c[0] != c[1] {
			t.Errorf("the entry has %v, want %v", c[0], c[1])
		}
	}

	// The schema's limits are behind a $ref, so prove they are applied.
	entry["description"] = strings.Repeat("a", 101)
	if resolved.Validate(entry) == nil {
		t.Error("a description of 101 characters passed the schema")
	}
}
