//go:build !unix

package installer

import "os/exec"

func ownGroup(*exec.Cmd) {}
