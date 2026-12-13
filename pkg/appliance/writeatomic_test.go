package appliance

import (
	"os"
	"path/filepath"
	"testing"
)

// A write that fails at the rename leaves what was there whole and no temporary file behind.
func TestWriteFileAtomicKeepsTheOldContentOnFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "record")
	if err := os.Mkdir(target, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "kept"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(target, []byte("new")); err == nil {
		t.Fatal("replacing a directory worked")
	}
	if b, err := os.ReadFile(filepath.Join(target, "kept")); //nolint:gosec // a test's own path
	err != nil || string(b) != "old" {
		t.Fatalf("old content lost: %q, %v", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".record.*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}
