package appliance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// A cancel interrupts the apply under way so that OpenTofu writes its state, and the job ends failed
// saying it was cancelled and by whom. A second cancel while it stops does nothing, and once it has
// ended there is nothing to cancel.
func TestCancelInterruptsTheRunAndLeavesItsState(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot send a process an interrupt")
	}
	a, _ := newAppliance(t)
	if err := os.MkdirAll(a.workdir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.workdir(), "terraform.tfvars.json"), []byte(`{"cluster_name":"slow"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	applying := make(chan struct{})
	var once sync.Once
	by := runner{user: "root@pam", until: time.Now().Add(time.Hour)}
	err := a.startIn(&a.job, by, "apply", nil, func(ctx context.Context, j *Job) error {
		return a.tofu(ctx, j, nil, func(line string) string {
			if strings.Contains(line, "Applying.") {
				once.Do(func() { close(applying) })
			}
			return line
		}, "apply")
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	select {
	case <-applying:
	case <-ctx.Done():
		t.Fatal("tofu never started applying")
	}
	job := a.job
	if err = a.Cancel("admin@pve"); err != nil {
		t.Fatalf("Cancel = %v", err)
	}
	if err = a.Cancel("other@pve"); err != nil {
		t.Errorf("a second Cancel = %v, want none", err)
	}
	select {
	case <-job.done:
	case <-ctx.Done():
		t.Fatal("the cancelled run never ended")
	}
	got := a.Current()
	if got == nil || got.State != StateFailed || !strings.Contains(got.Error, ErrCancelled.Error()) {
		t.Errorf("the run once cancelled = %+v", got)
	}
	if n := strings.Count(strings.Join(got.Log, "\n"), "Cancelled by"); n != 1 {
		t.Errorf("the log names the cancel %d times, want once:\n%v", n, got.Log)
	}
	if !strings.Contains(strings.Join(got.Log, "\n"), "Cancelled by admin@pve") {
		t.Errorf("the log does not say who cancelled:\n%v", got.Log)
	}
	if _, statErr := os.Stat(filepath.Join(a.Dir, "state-written")); statErr != nil {
		t.Errorf("tofu was not interrupted, so it wrote no state: %v", statErr)
	}
	if err = a.Cancel("admin@pve"); !errors.Is(err, ErrNothingRunning) {
		t.Errorf("Cancel once ended = %v, want ErrNothingRunning", err)
	}
	if err = a.startIn(&a.job, by, "apply", nil, func(context.Context, *Job) error { return nil }); err != nil {
		t.Fatalf("running again after a cancel: %v", err)
	}
	// The new run writes into the appliance's folder, so the test waits for it before it is removed.
	again := a.job
	select {
	case <-again.done:
	case <-ctx.Done():
		t.Fatal("the run after a cancel never ended")
	}
}

func TestCancelWithNothingRunning(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	if err := a.Cancel("admin@pve"); !errors.Is(err, ErrNothingRunning) {
		t.Errorf("Cancel = %v, want ErrNothingRunning", err)
	}
	// A job read back from disk has nothing to stop, however it was recorded.
	a.job = &Job{State: StateRunning}
	if err := a.Cancel("admin@pve"); !errors.Is(err, ErrNothingRunning) {
		t.Errorf("Cancel of a job read back = %v, want ErrNothingRunning", err)
	}
}
