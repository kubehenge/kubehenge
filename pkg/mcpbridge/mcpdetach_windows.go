package mcpbridge

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// detach keeps cmd running when the console that started this process is closed.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
}
