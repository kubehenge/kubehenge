package appliance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	roleAddress = moduleAddress + "proxmox_virtual_environment_role.audit"
	aclAddress  = moduleAddress + `proxmox_acl.clusters["/nodes audit"]`
	roleType    = "proxmox_virtual_environment_role"
)

// writeChanges leaves the plan the fake OpenTofu shows, each change as address, type and actions.
func writeChanges(t *testing.T, a *Appliance, changes ...resourceChange) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"resource_changes": changes})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, "plan.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func changeOf(address, kind string, actions ...string) resourceChange {
	return resourceChange{Address: address, Type: kind, Change: plannedActions{Actions: actions}}
}

// runAfterTalosconfig are the commands of a run after the early talosconfig apply.
func runAfterTalosconfig(t *testing.T, a *Appliance) [][]string {
	t.Helper()
	calls := tofuCalls(t, a)
	from := slices.IndexFunc(calls, func(args []string) bool { return args[0] == "plan" })
	if from < 0 {
		t.Fatalf("no plan in %q", calls)
	}
	return slices.DeleteFunc(calls[from:], func(args []string) bool { return args[0] != "plan" && args[0] != "apply" })
}

func commands(calls [][]string) []string {
	out := make([]string, 0, len(calls))
	for _, args := range calls {
		out = append(out, args[0])
	}
	return out
}

// The access the plan creates is applied on its own first, then the run plans again. The stage's
// summaries and -target warnings stay out of the log.
func TestAccessIsMadeInAStageOfItsOwn(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	writeChanges(t, a,
		changeOf(roleAddress, roleType, "create"),
		changeOf(aclAddress, "proxmox_acl", "delete", "create"),
		changeOf(moduleAddress+"proxmox_virtual_environment_pool.workload", "proxmox_virtual_environment_pool", "update"),
		changeOf(moduleAddress+"helm_release.kubehenge", "other", "create"),
	)
	j := applyWith(t, a, "pve1")
	if j.State != StateSucceeded {
		t.Fatalf("apply: %+v", j)
	}
	calls := runAfterTalosconfig(t, a)
	if got := commands(calls); !slices.Equal(got, []string{"plan", "apply", "plan", "apply"}) {
		t.Fatalf("commands %q", got)
	}
	want := []string{"apply", "-input=false", "-json", "-auto-approve", "-target=" + roleAddress, "-target=" + aclAddress}
	if !slices.Equal(calls[1], want) {
		t.Errorf("the stage ran %q, want %q", calls[1], want)
	}
	log := strings.Join(j.Log, "\n")
	for _, unwanted := range []string{"Resource targeting", "Apply complete!", "1 to add"} {
		if strings.Contains(log, unwanted) {
			t.Errorf("the log holds %q:\n%s", unwanted, log)
		}
	}
	if !strings.Contains(log, "role.audit: Creation complete") {
		t.Errorf("the log does not show what the stage made:\n%s", log)
	}
}

func TestACancelWaitsForTheAccessStage(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	writeChanges(t, a, changeOf(roleAddress, roleType, "create"))
	if err := os.WriteFile(filepath.Join(a.Dir, "hold-access"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(settings("pve1"), nil, passphrase, ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	eventually(t, "held the access stage", func() bool {
		_, err := os.Stat(filepath.Join(a.Dir, "holding-access"))
		return err == nil
	})
	if err := a.Cancel("admin@pve"); err != nil {
		t.Fatal(err)
	}
	// Long enough for an interrupt to reach the stage and end the job.
	time.Sleep(200 * time.Millisecond)
	if got := a.Current(); got.State != StateRunning {
		t.Fatalf("the cancel did not wait: %+v", got)
	}
	releaseApply(t, a)
	got := waitFor(t, a)
	if got.State != StateFailed || got.Error != ErrCancelled.Error()+", so run it again" {
		t.Errorf("the cancelled run = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(a.Dir, "access-cut")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stage was interrupted: %v", err)
	}
	if calls := commands(runAfterTalosconfig(t, a)); !slices.Equal(calls, []string{"plan", "apply"}) {
		t.Errorf("commands %q, want nothing after the stage", calls)
	}
}

// cancelledInTheAccessStage is a first setup cancelled during the access stage, whose state holds
// resources and no api_endpoint.
func cancelledInTheAccessStage(t *testing.T) *Appliance {
	t.Helper()
	a, ready := newAppliance(t)
	writeChanges(t, a, changeOf(roleAddress, roleType, "create"))
	if err := os.WriteFile(filepath.Join(a.Dir, "hold-access"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(settings("pve1"), nil, testPassphrase, ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	eventually(t, "held the access stage", func() bool {
		_, err := os.Stat(filepath.Join(a.Dir, "holding-access"))
		return err == nil
	})
	if err := a.Cancel("admin@pve"); err != nil {
		t.Fatal(err)
	}
	releaseApply(t, a)
	waitFor(t, a)
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	requirePassphrase(t, a)
	return a
}

func TestRemovalAfterACancelInTheAccessStage(t *testing.T) {
	t.Parallel()
	a := cancelledInTheAccessStage(t)
	gone := 0
	if err := a.Remove(testPassphrase, KeepBackups, ticket(), func(context.Context, *Job) error { return nil }, func(context.Context, *Job) { gone++ }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != StateSucceeded || gone != 1 || a.HasState() {
		t.Fatalf("removal: %+v, gone %d, state %v", j, gone, a.HasState())
	}
}

func TestCheckPassphraseAfterACancelInTheAccessStage(t *testing.T) {
	t.Parallel()
	a := cancelledInTheAccessStage(t)
	if err := a.CheckPassphrase(context.Background(), testPassphrase); err != nil {
		t.Fatal(err)
	}
	if err := a.CheckPassphrase(context.Background(), "the wrong passphrase entirely"); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
}

func TestNoStageWithoutNewAccess(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	writeChanges(t, a, changeOf(roleAddress, roleType, "update"), changeOf(moduleAddress+"helm_release.kubehenge", "other", "create"))
	if j := applyWith(t, a, "pve1"); j.State != StateSucceeded {
		t.Fatalf("apply: %+v", j)
	}
	if calls := commands(runAfterTalosconfig(t, a)); !slices.Equal(calls, []string{"plan", "apply"}) {
		t.Errorf("commands %q", calls)
	}
}

func TestAnAutomaticUpgradeMakesNoAccessStage(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	writeChanges(t, a, changeOf(roleAddress, roleType, "create"))
	if err := os.MkdirAll(a.workdir(), 0o700); err != nil {
		t.Fatal(err)
	}
	env, err := a.env(passphrase, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), accessFrozen{}, true)
	if err := a.applyOnce(ctx, &Job{}, env, ticket()); !errors.Is(err, ErrNeedsAdministrator) {
		t.Fatalf("applyOnce = %v", err)
	}
	if calls := commands(runAfterTalosconfig(t, a)); !slices.Equal(calls, []string{"plan"}) {
		t.Errorf("commands %q", calls)
	}
}
