package main

import (
	"os"
	"slices"
	"syscall"
	"testing"
)

// A dropped SSH session sends SIGHUP. The installer must see it to remove its half-made container,
// unless the process started with SIGHUP ignored (nohup), which must survive the drop.
func TestShutdownSignalsAndHangUp(t *testing.T) {
	t.Parallel()
	if hangUp == nil {
		t.Skip("no hang-up signal on this platform")
	}
	catches := func(ignored bool) []os.Signal {
		return shutdownSignals(func(s os.Signal) bool { return ignored && s == hangUp })
	}
	for _, want := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, hangUp} {
		if !slices.Contains(catches(false), want) {
			t.Errorf("shutdown signals %v lack %v", catches(false), want)
		}
	}
	if slices.Contains(catches(true), hangUp) {
		t.Errorf("a process started with SIGHUP ignored catches it: %v", catches(true))
	}
	if !slices.Contains(catches(true), os.Signal(syscall.SIGTERM)) {
		t.Errorf("SIGTERM dropped with SIGHUP ignored: %v", catches(true))
	}
}

// A script reads 130 after Ctrl+C and 143 after SIGTERM, as a shell gives for a command a signal ended.
func TestStoppedCodeIsTheShellsForInterruptAndTerminate(t *testing.T) {
	t.Parallel()
	for sig, want := range map[os.Signal]int{os.Interrupt: 130, syscall.SIGTERM: 143} {
		if got := stoppedCode(sig); got != want {
			t.Errorf("stoppedCode(%v) = %d, want %d", sig, got, want)
		}
	}
}
