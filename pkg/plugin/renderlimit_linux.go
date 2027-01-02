//go:build !race

package plugin

import "syscall"

// RLIMIT_DATA counts what the Go heap maps, not the address space it only reserves.
func limitMemory(bytes uint64) {
	_ = syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: bytes, Max: bytes})
}
