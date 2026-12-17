//go:build unix

package installer

import (
	"os/exec"
	"syscall"
)

// A direct SIGHUP from a dropped SSH session kills pct without its undo and leaves the guest locked
// in "create", so the command gets its own process group.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
