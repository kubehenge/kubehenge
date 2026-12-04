//go:build !unix

package installer

import "os/exec"

// ownGroup has nothing to do where there is no process group. The installer runs on Proxmox VE only.
func ownGroup(*exec.Cmd) {}
