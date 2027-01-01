//go:build !unix && !windows

package mcpbridge

import "os/exec"

func detach(*exec.Cmd) {}
