package templates

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// activeUnits is a fake systemctl that treats the given units as active and has no unit file.
func activeUnits(units ...string) string {
	return "#!/bin/sh\n[ \"$1\" = cat ] && exit 1\n[ \"$1\" = is-active ] || exit 1\nfor a in " + strings.Join(units, " ") + "; do [ \"$a\" = \"$3\" ] && exit 0; done\nexit 3\n"
}

const failingSystemctl = "#!/bin/sh\nexit 1\n"

// bootLogRun runs node/boot-log.sh with the given fake systemctl and a journalctl that counts its
// calls. It returns how many times the script ran journalctl.
func bootLogRun(t *testing.T, dir, systemctl string) int {
	t.Helper()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	for name, body := range map[string]string{"systemctl": systemctl, "journalctl": "#!/bin/sh\necho x >> '" + filepath.ToSlash(calls) + "'\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil { //nolint:gosec // fake commands must be executable
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs("node/boot-log.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", script, filepath.Join(dir, "out")) //nolint:gosec // the node's own script
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("boot-log.sh: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(calls) //nolint:gosec // the test's own temporary directory
	_ = os.Remove(calls)
	return strings.Count(string(b), "x")
}

func TestBootLogScriptSlowsOnceJoined(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("runs the node's POSIX shell script, which needs a Linux or macOS shell")
	}
	joined := activeUnits("cloud-final.service", "kubelet.service")
	marker := func(dir string) string { return filepath.Join(dir, "out", ".boot.log.joined") }
	age := func(dir string, d time.Duration) {
		t.Helper()
		old := time.Now().Add(-d)
		if err := os.Chtimes(marker(dir), old, old); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("a booting node copies every run", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		for range 3 {
			if bootLogRun(t, dir, activeUnits("kubelet.service")) == 0 {
				t.Fatal("no copy while cloud-init has not finished")
			}
		}
	})
	t.Run("a joined node skips within five minutes and copies after", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if bootLogRun(t, dir, joined) == 0 {
			t.Fatal("the first run did not copy")
		}
		if n := bootLogRun(t, dir, joined); n != 0 {
			t.Fatalf("a run within five minutes copied (%d journalctl calls)", n)
		}
		age(dir, 6*time.Minute)
		if bootLogRun(t, dir, joined) == 0 {
			t.Fatal("a run after five minutes did not copy")
		}
	})
	t.Run("the first run of a new boot copies within five minutes", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bootLogRun(t, dir, joined)
		if err := os.WriteFile(marker(dir), []byte("the id of an earlier boot\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if bootLogRun(t, dir, joined) == 0 {
			t.Fatal("no copy on the first run of a new boot")
		}
		if n := bootLogRun(t, dir, joined); n != 0 {
			t.Fatalf("the next run copied (%d journalctl calls)", n)
		}
	})
	t.Run("an agent gone inactive copies at once", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bootLogRun(t, dir, joined)
		if bootLogRun(t, dir, activeUnits("cloud-final.service")) == 0 {
			t.Fatal("no copy with the agent inactive")
		}
	})
	t.Run("a failing systemctl copies", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bootLogRun(t, dir, joined)
		if bootLogRun(t, dir, failingSystemctl) == 0 {
			t.Fatal("no copy with systemctl failing")
		}
	})
}
