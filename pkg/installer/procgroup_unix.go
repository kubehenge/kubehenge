//go:build unix

package installer

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the command in a process group of its own, so the hang-up a dropped SSH session
// sends to the terminal's foreground group never reaches it. A direct SIGHUP kills pct without its
// undo and leaves the guest locked in "create". The SIGTERM the installer sends on its own hang-up
// or Ctrl+C is the one pct cleans up after.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
