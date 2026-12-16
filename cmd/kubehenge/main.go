// Command kubehenge manages Kubehenge, Kubernetes for Proxmox VE.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/kubehenge/kubehenge/pkg/cli"
)

// shutdownSignals are the signals that end a run. SIGHUP is what a dropped SSH session sends, and
// the installer removes its half-made container on it as on Ctrl+C. A process started with SIGHUP
// ignored (nohup) keeps ignoring it, so an install it runs survives a dropped session.
func shutdownSignals(ignored func(os.Signal) bool) []os.Signal {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if hangUp != nil && !ignored(hangUp) {
		signals = append(signals, hangUp)
	}
	return signals
}

// stoppedCode is the exit status shells give a command a signal ended, 128 plus the signal's number.
// Any other signal, a hang-up included, exits 1 as a failure does.
func stoppedCode(sig os.Signal) int {
	const shellBase = 128
	switch sig {
	case os.Interrupt:
		return shellBase + int(syscall.SIGINT)
	case syscall.SIGTERM:
		return shellBase + int(syscall.SIGTERM)
	}
	return 1
}

func main() {
	limitMemory()
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, shutdownSignals(signal.Ignored)...)
	var caught atomic.Value
	go func() {
		caught.Store(<-signals)
		cancel()
	}()
	err := cli.Execute(ctx, cli.NewRoot())
	cancel()
	if err == nil {
		return
	}
	if code, ok := errors.AsType[cli.ExitError](err); ok {
		os.Exit(int(code))
	}
	if sig, stopped := caught.Load().(os.Signal); stopped {
		fmt.Fprintln(os.Stderr, "kubehenge: the command was stopped")
		os.Exit(stoppedCode(sig))
	}
	fmt.Fprintln(os.Stderr, "kubehenge:", err)
	os.Exit(1)
}
