package installer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const logRounding = 100 * time.Millisecond

type Exec interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

type CmdError struct {
	Command string
	Stderr  string
	Code    int
	Err     error
}

func (e *CmdError) Error() string {
	msg := fmt.Sprintf("%s: %v", e.Command, e.Err)
	if s := strings.TrimSpace(e.Stderr); s != "" {
		msg += ": " + s
	}
	return msg
}

func (e *CmdError) Unwrap() error { return e.Err }

type OSExec struct {
	Log io.Writer
	mu  sync.Mutex
}

func (e *OSExec) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // running the command it is given is what an Exec does.
	// pct passes SIGTERM on to its worker, which undoes half-done work and frees the guest lock. A
	// SIGKILL would leave the guest locked, so it comes only after commandStopWait.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = commandStopWait
	ownGroup(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	line := strings.Join(append([]string{name}, args...), " ")
	e.logf("%s %s $ %s\n%s%s", start.UTC().Format(time.RFC3339), time.Since(start).Round(logRounding), line, stdout.String(), stderr.String())
	if err != nil {
		e.logf("error: %v\n", err)
		code := -1
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			code = exit.ExitCode()
			err = fmt.Errorf("exit status %d", code)
		}
		return stdout.String(), &CmdError{Command: line, Stderr: stderr.String(), Code: code, Err: err}
	}
	return stdout.String(), nil
}

func (e *OSExec) logf(format string, args ...any) {
	if e.Log == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, _ = fmt.Fprintf(e.Log, format, args...)
}
