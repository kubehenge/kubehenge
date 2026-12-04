package cli

import (
	"context"
	"io"
	"os"
	"testing"

	ctrl "sigs.k8s.io/controller-runtime"
)

// controller-runtime prints a notice and a stack trace to stderr when it logs and no logger was
// set. Execute sets one, so a command that never sets its own leaves stderr empty.
//
//nolint:paralleltest // it swaps the process's stderr
func TestExecuteLeavesControllerRuntimesLoggerSet(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = stderr })

	root := NewRoot()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"cluster", "pool", "--help"})
	if err = Execute(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	ctrl.Log.WithName("probe").Info("a line")
	os.Stderr = stderr
	_ = w.Close()
	got, _ := io.ReadAll(r)
	if len(got) != 0 {
		t.Fatalf("stderr carries %q", got)
	}
}
