//go:build !windows

package ui

import "syscall"

const errRefused = syscall.ECONNREFUSED
