//go:build unix

package main

import (
	"os"
	"syscall"
)

var hangUp os.Signal = syscall.SIGHUP
