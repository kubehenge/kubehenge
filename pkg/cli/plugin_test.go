package cli

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

func TestPluginNewCheckSign(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, keyFile := filepath.Join(dir, "plugin.yaml"), filepath.Join(dir, "plugin.key")
	if out, err := run(t, "plugin", "new", "acme.podview", "--file", file); err != nil {
		t.Fatal(out, err)
	}
	if _, err := run(t, "plugin", "new", "acme.podview", "--file", file); err == nil {
		t.Error("new wrote over a file")
	}
	seed := base64.StdEncoding.EncodeToString(make([]byte, ed25519.SeedSize))
	if err := os.WriteFile(keyFile, []byte(seed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, "plugin", "sign", file, "--key-file", keyFile); err == nil || !strings.Contains(out, "title") && !strings.Contains(out, "version") {
		t.Errorf("signed a file that fails the check: %s %v", out, err)
	}
	if _, err := os.Stat(file + ".sig"); err == nil {
		t.Fatal("a signature was written for a file that fails the check")
	}
	raw, err := os.ReadFile(file) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	filled := strings.NewReplacer("TITLE", "a", "DESCRIPTION", "a", "LICENSE", "a", "DIGEST", strings.Repeat("a", 64)).
		Replace(string(raw))
	if err = os.WriteFile(file, []byte(filled), 0o600); err != nil { //nolint:gosec // the test's own file
		t.Fatal(err)
	}
	if out, failed := run(t, "plugin", "check", file, "--offline"); failed != nil {
		t.Fatal(out, failed)
	}
	out, err := run(t, "plugin", "sign", file, "--key-file", keyFile)
	if err != nil {
		t.Fatal(out, err)
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		t.Fatal(out, err)
	}
	sig, err := os.ReadFile(file + ".sig") //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	if _, err = plugin.Read([]byte(filled), string(sig), []ed25519.PublicKey{pub}, plugin.Outside); err != nil {
		t.Fatal(err)
	}
}
