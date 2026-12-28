package appliance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// applied makes a management cluster that a removal may start on.
func appliedForRemoval(t *testing.T) *Appliance {
	t.Helper()
	a, ready := newAppliance(t)
	if err := a.Apply(settings("pve1"), nil, testPassphrase, ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	requirePassphrase(t, a)
	return a
}

// A removal cut off after its destroy ended finds a state with no outputs, and clears what is left
// rather than blaming the passphrase.
func TestRemovalCutAfterTheDestroyClearsWhatIsLeft(t *testing.T) {
	t.Parallel()
	a := appliedForRemoval(t)
	if err := os.WriteFile(filepath.Join(a.Dir, "destroyed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ran := len(tofuCalls(t, a))
	before, gone := 0, 0
	step := func(context.Context, *Job) error { before++; return nil }
	if err := a.Remove(testPassphrase, KeepBackups, ticket(), step, func(context.Context, *Job) { gone++ }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	if j.State != StateSucceeded || gone != 1 || before != 0 || a.Ready() || a.HasState() {
		t.Fatalf("removal: %+v, gone %d, before %d, ready %v, state %v", j, gone, before, a.Ready(), a.HasState())
	}
	for _, call := range tofuCalls(t, a)[ran:] {
		if len(call) > 0 && (call[0] == "plan" || call[0] == "apply") {
			t.Errorf("a destroyed cluster was destroyed again: %v", call)
		}
	}
}

// The state is the last thing a removal clears, so that a removal cut off while clearing runs again.
func TestRemovalClearsTheStateLast(t *testing.T) {
	t.Parallel()
	a := appliedForRemoval(t)
	// A file that cannot be removed stands for a cut at that step.
	stuck := a.etcdStartsPath()
	if err := os.MkdirAll(filepath.Join(stuck, "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.forgetRemoved(); err == nil {
		t.Fatal("clearing went on past a file it could not remove")
	}
	if !a.HasState() {
		t.Fatal("the state was cleared before the rest, so a second removal finds nothing to remove")
	}
	if err := os.RemoveAll(stuck); err != nil {
		t.Fatal(err)
	}
	if err := a.forgetRemoved(); err != nil || a.HasState() {
		t.Fatalf("the second clearing: %v, state %v", err, a.HasState())
	}
}

// A removal that failed after it began keeps an apply from making a second backup volume, until the
// removal is run again and ends.
func TestApplyWaitsForAnUnfinishedRemoval(t *testing.T) {
	t.Parallel()
	a := appliedForRemoval(t)
	tfvars := filepath.Join(a.Dir, "management", "terraform.tfvars.json")
	good, err := os.ReadFile(tfvars) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tfvars, []byte(`{"fail":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove(testPassphrase, KeepBackups, ticket(), func(context.Context, *Job) error { return nil }, func(context.Context, *Job) {}); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != StateFailed {
		t.Fatalf("the destroy that was made to fail: %+v", j)
	}
	if err := a.Apply(settings("pve1"), nil, testPassphrase, ticket(), func(context.Context, []byte) error { return nil }); !errors.Is(err, ErrRemovalUnfinished) {
		t.Fatalf("apply after a removal that failed: %v", err)
	}
	if err := os.WriteFile(tfvars, good, 0o600); err != nil { //nolint:gosec // the test's own file
		t.Fatal(err)
	}
	if err := a.Remove(testPassphrase, KeepBackups, ticket(), func(context.Context, *Job) error { return nil }, func(context.Context, *Job) {}); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != StateSucceeded || a.removalUnfinished() {
		t.Fatalf("the removal run again: %+v, marker %v", j, a.removalUnfinished())
	}
}
