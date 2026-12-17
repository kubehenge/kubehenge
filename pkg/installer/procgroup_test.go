//go:build unix

package installer

import (
	"context"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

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
