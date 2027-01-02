package appliance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTofuRefusesWhereTheDiskHasNoRoom(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"init", "apply", "destroy", "state"} {
		a := &Appliance{Dir: t.TempDir(), Tofu: fakeTofu}
		a.FreeSpace = func(string) (uint64, error) { return 10 * mebibyte, nil }
		err := a.tofu(t.Context(), &Job{}, nil, plainLine, command)
		if err == nil || !strings.Contains(err.Error(), "has 10 MiB free and OpenTofu needs 320 MiB") || !strings.Contains(err.Error(), "pct resize") {
			t.Errorf("%s with no room = %v", command, err)
		}
		if _, statErr := os.Stat(filepath.Join(a.Dir, "fake-tofu.log")); statErr == nil {
			t.Errorf("%s ran although the disk had no room", command)
		}
	}
}

func TestTofuNeedsOnlyTheMarginOnceProvidersAreInstalled(t *testing.T) {
	t.Parallel()
	a := &Appliance{Dir: t.TempDir(), Tofu: fakeTofu}
	if err := os.MkdirAll(filepath.Join(a.workdir(), ".terraform", "providers"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.FreeSpace = func(string) (uint64, error) { return 100 * mebibyte, nil }
	if err := a.checkRoom(a.workdir(), "apply"); err != nil {
		t.Errorf("room for the margin = %v", err)
	}
	a.FreeSpace = func(string) (uint64, error) { return 32 * mebibyte, nil }
	if err := a.checkRoom(a.workdir(), "apply"); err == nil || !strings.Contains(err.Error(), "needs 64 MiB") {
		t.Errorf("room below the margin = %v", err)
	}
	if err := a.checkRoom(a.workdir(), "plan"); err != nil {
		t.Errorf("a plan writes no state: %v", err)
	}
}
