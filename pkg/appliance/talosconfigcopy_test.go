package appliance

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const wantTalosconfig = "context: management\ncontexts:\n  management:\n    endpoints: [10.0.0.11, 10.0.0.12]\n"

// isTalosconfigApply tells the first run's targeted apply from the full apply of a plan.
func isTalosconfigApply(args []string) bool {
	return args[0] == "apply" && slices.Contains(args, "-target="+machineSecretsAddress)
}

func firstRunWith(t *testing.T, a *Appliance, word string) {
	t.Helper()
	s := settings("pve1")
	switch word {
	case "held":
		s.ControllerImage = "held"
	case "fail":
		s.SearchDomains = []string{"fail"}
	}
	if err := a.Apply(s, nil, passphrase, ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func hasCopy(a *Appliance) func() bool {
	return func() bool { _, err := os.Stat(a.talosconfigCopyPath()); return err == nil }
}

// The first run keeps the talosconfig before its full apply, so that it downloads while that apply
// runs, and the apply is not what made it.
func TestTalosconfigDownloadsDuringAFirstApply(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	firstRunWith(t, a, "held")
	eventually(t, "kept the talosconfig", hasCopy(a))
	got, err := a.Credential(t.Context(), passphrase, "talosconfig")
	if err != nil || string(got) != wantTalosconfig {
		t.Fatalf("Credential during the run = %q, %v", got, err)
	}
	if _, err := a.Credential(t.Context(), passphrase, "kubeconfig"); !errors.Is(err, ErrBusy) {
		t.Fatalf("the kubeconfig during the run: %v, want ErrBusy", err)
	}
	releaseApply(t, a)
	waitFor(t, a)
}

// A first apply that failed leaves no outputs in the state, and the kept talosconfig still serves.
// A wrong passphrase is refused as it is for the state, and a rerun on the same secrets keeps the
// same talosconfig, also for a service that restarted in between.
func TestTalosconfigDownloadsAfterAFailedFirstApply(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	firstRunWith(t, a, "fail")
	if j := waitFor(t, a); j.State != StateFailed {
		t.Fatalf("job = %+v", j)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	requirePassphrase(t, a)
	got, err := a.Credential(t.Context(), passphrase, "talosconfig")
	if err != nil || string(got) != wantTalosconfig {
		t.Fatalf("Credential after the failed run = %q, %v", got, err)
	}
	if _, err = a.Credential(t.Context(), "the wrong passphrase entirely", "talosconfig"); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	sealed, err := os.ReadFile(a.talosconfigCopyPath())
	if err != nil {
		t.Fatal(err)
	}

	restarted := &Appliance{Dir: a.Dir, KeyDir: a.KeyDir, Module: a.Module, Tofu: a.Tofu, Log: a.Log, KeyWorkFactor: a.KeyWorkFactor}
	got, err = restarted.Credential(t.Context(), passphrase, "talosconfig")
	if err != nil || string(got) != wantTalosconfig {
		t.Fatalf("Credential after a restart = %q, %v", got, err)
	}
	firstRunWith(t, restarted, "fail")
	waitFor(t, restarted)
	key, err := restarted.statePassphrase(t.Context(), passphrase)
	if err != nil {
		t.Fatal(err)
	}
	again, found, err := restarted.keptTalosconfig(key)
	if err != nil || !found || string(again) != wantTalosconfig {
		t.Fatalf("the talosconfig after a rerun = %q, %v, %v", again, found, err)
	}
	if entries, _ := filepath.Glob(filepath.Join(a.Dir, "management", "*talosconfig*")); len(entries) != 1 {
		t.Fatalf("copies after a rerun: %v (the first held %d bytes)", entries, len(sealed))
	}
}

// Once the apply has succeeded the state answers, and what it holds is what the first run kept.
func TestKeptTalosconfigEqualsTheStatesAfterSuccess(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	firstRunWith(t, a, "")
	if j := waitFor(t, a); j.State != StateSucceeded {
		t.Fatalf("job = %+v", j)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Taken from the state itself, not the copy.
	fromState, err := a.Credential(t.Context(), passphrase, "talosconfig")
	if err != nil {
		t.Fatal(err)
	}
	key, err := a.statePassphrase(t.Context(), passphrase)
	if err != nil {
		t.Fatal(err)
	}
	kept, found, err := a.keptTalosconfig(key)
	if err != nil || !found || !bytes.Equal(kept, fromState) {
		t.Fatalf("kept %q (found %v, %v), the state holds %q", kept, found, err, fromState)
	}
	// A run on a cluster that is up keeps nothing new.
	before := len(tofuCalls(t, a))
	a.keepTalosconfig(t.Context(), &Job{}, a.stateEnv(key), key)
	if len(tofuCalls(t, a)) != before {
		t.Fatal("a cluster that is up had its talosconfig applied again")
	}
}

// Removing the management cluster takes the kept talosconfig with it.
func TestKeptTalosconfigGoesWithTheRemoval(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	firstRunWith(t, a, "")
	waitFor(t, a)
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasCopy(a)() {
		t.Fatal("no talosconfig kept by the first run")
	}
	if err := a.Remove(passphrase, KeepBackups, ticket(), func(context.Context, *Job) error { return nil }, func(context.Context, *Job) {}); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != StateSucceeded {
		t.Fatalf("removal: %+v", j)
	}
	eventually(t, "removed the kept talosconfig", func() bool { return !hasCopy(a)() })
}

// The kept copy is the first install's. A later run on a cluster that is up serves the state's
// talosconfig, never that older copy.
func TestKeptTalosconfigIsNotServedAfterTheFirstInstall(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	firstRunWith(t, a, "")
	if j := waitFor(t, a); j.State != StateSucceeded {
		t.Fatalf("job = %+v", j)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := a.statePassphrase(t.Context(), passphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.sealTalosconfig([]byte("stale first-install talosconfig"), key); err != nil {
		t.Fatal(err)
	}
	firstRunWith(t, a, "held")
	got, err := a.Credential(t.Context(), passphrase, "talosconfig")
	if string(got) == "stale first-install talosconfig" {
		t.Fatalf("served the first install's copy during a later run: %v", err)
	}
	releaseApply(t, a)
	waitFor(t, a)
}
