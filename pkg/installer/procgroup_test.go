//go:build unix

package installer

import (
	"context"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A command the installer runs is in a process group of its own, so a terminal's hang-up or Ctrl+C
// reaches the installer alone and it stops the command with the SIGTERM pct cleans up after.
func TestRunsCommandsInOwnProcessGroup(t *testing.T) {
	t.Parallel()
	out, err := (&OSExec{}).Run(context.Background(), "sh", "-c", "ps -o pgid= -p $$")
	if err != nil {
		t.Skipf("no ps: %v", err)
	}
	got, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("pgid %q: %v", out, err)
	}
	if got == syscall.Getpgrp() {
		t.Errorf("command runs in the installer's process group %d", got)
	}
}
