//go:build unix

package appliance

import "syscall"

const noFollow = syscall.O_NOFOLLOW
