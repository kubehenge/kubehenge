//go:build unix

package mcpbridge

import (
	"os/exec"
	"syscall"
)

// detach keeps cmd running when the shell that started this process is ended.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
