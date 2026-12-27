//go:build !unix && !windows

package mcpbridge

import "os/exec"

// detach leaves cmd as it is: there is nothing to detach from here.
func detach(*exec.Cmd) {}
