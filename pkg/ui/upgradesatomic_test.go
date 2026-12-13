package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readRecord(p string) ([]byte, error) { return os.ReadFile(p) } //nolint:gosec // a test's own path

// A record that is replaced leaves the file it replaced whole, which a write in place does not.
func linkedRecord(t *testing.T, path string) string {
	t.Helper()
	old := path + ".old"
	if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(old, path); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	return old
}

func TestUpgradeRecordsAreReplacedNotRewritten(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	h.clock = time.Date(2026, 10, 14, 4, 0, 0, 0, time.UTC)
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"patch","hour":4}`), 0o600); err != nil {
		t.Fatal(err)
	}
	last := linkedRecord(t, up.SettingsPath+".last")
	mgmt := linkedRecord(t, up.managementPath())
	if _, ok := up.due(false); !ok {
		t.Fatal("not due")
	}
	up.managementStarted()
	for _, p := range []string{last, mgmt} {
		if b, err := readRecord(p); err != nil || string(b) != "old" {
			t.Fatalf("%s was rewritten in place: %q, %v", filepath.Base(p), b, err)
		}
	}
	for _, p := range []string{up.SettingsPath + ".last", up.managementPath()} {
		if b, err := readRecord(p); err != nil || string(b) == "old" {
			t.Fatalf("%s not replaced: %q, %v", filepath.Base(p), b, err)
		}
	}
}

func TestUnreadableUpgradeSettingsAreReportedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	old := linkedRecord(t, up.SettingsPath)
	if got := up.settings().Policy; got != "off" {
		t.Fatalf("unreadable settings gave policy %q", got)
	}
	if !up.warnedSettings.Load() {
		t.Fatal("an unreadable settings file went unreported")
	}
	if b, _ := readRecord(old); string(b) != "old" {
		t.Fatalf("settings changed: %q", b)
	}
}
