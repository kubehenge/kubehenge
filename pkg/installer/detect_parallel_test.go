package installer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDetectRunsIndependentCommandsAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	slow := 150 * time.Millisecond
	h.exec.hook = func(cmd string) {
		if strings.HasPrefix(cmd, "pvesh") || strings.HasPrefix(cmd, "pvesm") || strings.HasPrefix(cmd, "pvecm") {
			time.Sleep(slow)
		}
	}
	start := time.Now()
	if _, err := h.node.Detect(context.Background(), &Config{}); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	h.exec.mu.Lock()
	slowCalls := 0
	for _, c := range h.exec.calls {
		if strings.HasPrefix(c, "pvesh") || strings.HasPrefix(c, "pvesm") || strings.HasPrefix(c, "pvecm") {
			slowCalls++
		}
	}
	h.exec.mu.Unlock()
	if slowCalls < 8 {
		t.Fatalf("only %d slow commands ran", slowCalls)
	}
	// In series the slow commands alone take slowCalls * slow. Three rounds is a generous bound.
	if limit := 4 * slow; took > limit {
		t.Errorf("detection took %v for %d slow commands, over %v", took, slowCalls, limit)
	}
}

func TestDetectStorageErrorUnchanged(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.fail("pvesm status --content rootdir", 2)
	_, err := h.node.Detect(context.Background(), &Config{})
	var ce *CmdError
	if err == nil || !strings.HasPrefix(err.Error(), "listing storages: ") || !errors.As(err, &ce) || !strings.Contains(ce.Command, "rootdir") {
		t.Fatalf("got %v", err)
	}
}

func TestDetectStopsOnCancel(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.stall("pvesh get /cluster/nextid")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		_, _ = h.node.Detect(ctx, &Config{})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("detection did not stop")
	}
}
