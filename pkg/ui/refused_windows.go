package ui

import "golang.org/x/sys/windows"

// Windows reports its own code, which syscall.ECONNREFUSED does not match.
const errRefused = windows.WSAECONNREFUSED
