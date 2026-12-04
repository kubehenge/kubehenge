package templates

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDrivesFollowTheMedium(t *testing.T) {
	t.Parallel()
	if got := (&Recipe{Medium: &MediumPlan{}}).drives(); got != "ide2,ide3" {
		t.Errorf("an offline recipe has drives %q, want the seed and the medium", got)
	}
	if got := (&Recipe{}).drives(); got != "ide2,net0" {
		t.Errorf("a networked recipe has drives %q, want the seed and the network card", got)
	}
}

func TestNoNetworkSeedDisablesCloudInitsNetwork(t *testing.T) {
	t.Parallel()
	if noNetwork != "network:\n  config: disabled\n" {
		t.Errorf("network-config %q", noNetwork)
	}
}

// A runner that died leaves its medium's folder, which only the next sweep of the old ones removes.
func TestSweepMediaKeepsABuildUnderWay(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	old, young, other := filepath.Join(tmp, mediumTempPrefix+"old"), filepath.Join(tmp, mediumTempPrefix+"young"), filepath.Join(tmp, "unrelated")
	for _, d := range []string{old, young, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := os.Chtimes(old, now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sweepMedia(time.Hour, now)
	for dir, want := range map[string]bool{old: false, young: true, other: true} {
		if _, err := os.Stat(dir); (err == nil) != want {
			t.Errorf("%s exists: %t, want %t", filepath.Base(dir), err == nil, want)
		}
	}
}
