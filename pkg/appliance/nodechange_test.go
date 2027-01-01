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

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func threeNodes(nodes ...string) *Settings {
	s := settings(nodes[0])
	s.Nodes = nodes
	s.NodeAddresses = []string{"10.0.0.11/24", "10.0.0.12/24", "10.0.0.13/24"}
	return s
}

func TestAMemberStaysOnItsNodeUnlessOneMovesToAnEmptyNode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		nodes  []string
		placed []string
		want   string
	}{
		"unchanged":             {[]string{"a", "b", "c"}, []string{"a", "b", "c"}, ""},
		"a doubled list":        {[]string{"a", "b", "a"}, []string{"a", "b", "a"}, ""},
		"first member moves":    {[]string{"b", "b", "a"}, []string{"a", "b", "a"}, "kubehenge-cp-0 stays on a, where the backup volume is."},
		"a sole member moves":   {[]string{"a", "d", "c"}, []string{"a", "b", "c"}, "kubehenge-cp-1 stays on b. A move needs a node holding several management nodes."},
		"move off the double":   {[]string{"a", "b", "c"}, []string{"a", "b", "a"}, ""},
		"move onto a holder":    {[]string{"a", "b", "b"}, []string{"a", "b", "a"}, "b already holds a management node."},
		"two moves":             {[]string{"a", "c", "c"}, []string{"a", "b", "a"}, "One management node moves at a time."},
		"replaced, any node":    {[]string{"a", "b", "d"}, []string{"a", "b", ""}, ""},
		"two replaced, any":     {[]string{"a", "d", "d"}, []string{"a", "", ""}, ""},
		"a member kept doubled": {[]string{"a", "b", "a"}, []string{"a", "", "a"}, ""},
	} {
		err := threeNodes(c.nodes...).KeepsFixed(threeNodes("a", "b", "a"), c.placed)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestPlacementDropsMembersOnGoneNodes(t *testing.T) {
	t.Parallel()
	vms := []pve.Member{
		{VMID: 100, Node: "a", Name: "kubehenge-cp-0"},
		{VMID: 101, Node: "gone", Name: "kubehenge-cp-1"},
		{VMID: 102, Node: "c", Name: "kubehenge-cp-2"},
		{VMID: 103, Node: "a", Name: "kubehenge-cp-3"},
	}
	if got, want := Placement(vms, []string{"a", "c"}, 3), []string{"a", "", "c"}; !slices.Equal(got, want) {
		t.Errorf("placed %q, want %q", got, want)
	}
	if got, want := Placement(vms, nil, 3), []string{"a", "gone", "c"}; !slices.Equal(got, want) {
		t.Errorf("an empty cluster list proves no node gone: %q, want %q", got, want)
	}
	if got, want := Placement(vms[:1], []string{"a"}, 3), []string{"a", "", ""}; !slices.Equal(got, want) {
		t.Errorf("members without a VM: %q, want %q", got, want)
	}
}

func etcdOf(healthy ...bool) provisioner.EtcdSet {
	var set provisioner.EtcdSet
	for i, h := range healthy {
		set.Members = append(set.Members, provisioner.EtcdMemberHealth{Machine: MemberName(i), Healthy: h})
	}
	return set
}

func TestAReplacementIsRuledOutByEtcd(t *testing.T) {
	t.Parallel()
	was := threeNodes("a", "b", "c")
	now := threeNodes("a", "b", "d")
	for name, c := range map[string]struct {
		placed []string
		set    provisioner.EtcdSet
		want   string
	}{
		"gone and silent":   {[]string{"a", "b", ""}, etcdOf(true, true, false), ""},
		"gone but running":  {[]string{"a", "b", ""}, etcdOf(true, true, true), "kubehenge-cp-2 still runs. Power off c before replacing it."},
		"another unhealthy": {[]string{"a", "b", ""}, etcdOf(true, false, false), "kubehenge-cp-1 is not healthy. Replacing kubehenge-cp-2 now would cost etcd its quorum."},
		"the majority lost": {[]string{"a", "", ""}, etcdOf(true, false, false), "etcd has lost its majority. Recreate the management cluster from a snapshot."},
	} {
		got := strings.Join(now.NodeChangeEtcd(was, c.placed, c.set), " ")
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	moved := threeNodes("a", "b", "d")
	if got := strings.Join(moved.NodeChangeEtcd(threeNodes("a", "b", "a"), []string{"a", "b", "a"}, etcdOf(true, false, true)), " "); !strings.Contains(got, "Move kubehenge-cp-2 once every management node is.") {
		t.Errorf("a move with an unhealthy member: %q", got)
	}
}

func TestAChangeOfNodesIsExplainedBeforeItRuns(t *testing.T) {
	t.Parallel()
	notes := strings.Join(threeNodes("a", "b", "a").NodeChangeNotes(threeNodes("a", "b", "c"), []string{"a", "b", ""}), "\n")
	for _, want := range []string{
		"kubehenge-cp-2 is made again on a with an empty disk and rejoins etcd.",
		"a then holds 2 of 3 management nodes. Move one once a new node joins.",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q: %s", want, notes)
		}
	}
	if notes := threeNodes("a", "b", "d").NodeChangeNotes(threeNodes("a", "b", "a"), []string{"a", "b", "a"}); !strings.Contains(strings.Join(notes, " "), "kubehenge-cp-2 moves to d while running.") {
		t.Errorf("a move: %q", notes)
	}
	if notes := threeNodes("a", "b", "c").NodeChangeNotes(threeNodes("a", "b", "c"), []string{"a", "b", "c"}); len(notes) != 0 {
		t.Errorf("no change: %q", notes)
	}
	first := strings.Join(threeNodes("d", "b", "c").NodeChangeNotes(threeNodes("a", "b", "c"), []string{"", "b", "c"}), " ")
	if !strings.Contains(first, "The backup volume on a is lost") {
		t.Errorf("the first member made again: %q", first)
	}
}

type fakeReads struct {
	members   []string
	vms       []pve.Member
	disks     []string
	stores    []pve.Storage
	nodes     []pve.Node
	noMigrate bool
	err       error
	diskErr   error
	// detachedAfter, where set, is how many reads of a VM's disks list a volume's before only its own.
	detachedAfter, diskReads int
	// afterFirstCheck changes what Proxmox VE lists once the first check has read the disks.
	afterFirstCheck, afterSecondCheck func(*fakeReads)
}

func (f *fakeReads) ClusterMembers(context.Context, *pve.Ticket) ([]string, error) {
	return f.members, f.err
}

func (f *fakeReads) PoolMembers(context.Context, *pve.Ticket, string) ([]pve.Member, error) {
	return f.vms, nil
}

func (f *fakeReads) Storages(context.Context, *pve.Ticket) ([]pve.Storage, error) {
	return f.stores, nil
}

func (f *fakeReads) Nodes(context.Context, *pve.Ticket) ([]pve.Node, error) {
	return f.nodes, nil
}

func (f *fakeReads) Privileges(context.Context, *pve.Ticket, string) (pve.Privileges, error) {
	return pve.Privileges{MigratePrivilege: !f.noMigrate}, nil
}

func (f *fakeReads) VMDisks(context.Context, *pve.Ticket, string, int) ([]string, error) {
	f.diskReads++
	disks, err := f.disks, f.diskErr
	if f.detachedAfter > 0 && f.diskReads > f.detachedAfter {
		disks = disks[:1]
	}
	if f.afterFirstCheck != nil && f.diskReads == 1 {
		f.afterFirstCheck(f)
	}
	if f.afterSecondCheck != nil && f.diskReads == 2 {
		f.afterSecondCheck(f)
	}
	return disks, err
}

func stateOn(t *testing.T, a *Appliance) {
	t.Helper()
	instance := func(index int, node string, id int) map[string]any {
		return map[string]any{"index_key": index, "attributes": map[string]any{"node_name": node, "vm_id": id, "name": MemberName(index)}}
	}
	state, err := json.Marshal(map[string]any{"version": 4, "resources": []any{
		map[string]any{
			"module": "module.management", "mode": "managed", "type": "proxmox_virtual_environment_vm", "name": "node",
			"instances": []any{instance(0, "a", 100), instance(1, "b", 101), instance(2, "gone", 102)},
		},
		map[string]any{
			"module": "module.management", "mode": "data", "type": "talos_client_configuration", "name": "this",
			"instances": []any{map[string]any{"attributes": map[string]any{"talos_config": "context: management\ncontexts:\n  management:\n    endpoints: [10.0.0.11]\n"}}},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(a.Dir, "pulled-state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
}

func appliedOn(t *testing.T, reads *fakeReads) *Appliance {
	t.Helper()
	a, ready := newAppliance(t)
	first := threeNodes("a", "b", "gone")
	if err := a.Apply(first, nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	<-ready
	stateOn(t, a)
	a.Reads = reads
	return a
}

func TestAGoneNodesEntriesLeaveTheStateBeforeTheApply(t *testing.T) {
	t.Parallel()
	reads := &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{
		{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "b", Name: "kubehenge-cp-1"},
	}}
	a := appliedOn(t, reads)
	now := threeNodes("a", "b", "d")
	if err := a.Apply(now, []string{"a", "b", ""}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job %s: %v", j.State, j.Log)
	}
	removed, _ := os.ReadFile(filepath.Join(a.Dir, "state-rm"))
	if got := strings.TrimSpace(string(removed)); got != "module.management.proxmox_virtual_environment_vm.node[2]" {
		t.Errorf("removed from the state: %q", got)
	}
}

func TestTheRunRechecksEtcdBeforeRemovingAnything(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		health []bool
		want   string
	}{
		"a second member fails after the request": {[]bool{true, false, false}, "kubehenge-cp-1 is not healthy. Replacing kubehenge-cp-2 now would cost etcd its quorum."},
		"the dead node came back":                 {[]bool{true, true, true}, "kubehenge-cp-2 still runs. Power off gone before replacing it."},
		"health still holds":                      {[]bool{true, true, false}, ""},
	} {
		reads := &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{
			{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "b", Name: "kubehenge-cp-1"},
		}}
		a := appliedOn(t, reads)
		a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return etcdOf(c.health...), true, nil }
		if err := a.Apply(threeNodes("a", "b", "d"), []string{"a", "b", ""}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		j := waitFor(t, a)
		_, statErr := os.Stat(filepath.Join(a.Dir, "state-rm"))
		if c.want == "" {
			if j.State != "succeeded" || statErr != nil {
				t.Errorf("%s: job %s %q, state removal %v", name, j.State, j.Error, statErr)
			}
			continue
		}
		if j.State == "succeeded" || !strings.Contains(j.Error, c.want) {
			t.Errorf("%s: job %s: %q", name, j.State, j.Error)
		}
		if _, err := os.Stat(filepath.Join(a.Dir, "state-rm")); err == nil {
			t.Errorf("%s: the state was changed", name)
		}
		if saved := a.SavedSettings().Nodes; !slices.Equal(saved, []string{"a", "b", "gone"}) {
			t.Errorf("%s: the refused nodes were saved, so the next run would skip the checks: %v", name, saved)
		}
	}
}

func TestARunAfterOneCutOffBeforeTheRemovalChecksEtcdToo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		health []bool
		want   string
	}{
		"a second member is down": {[]bool{true, false, false}, "kubehenge-cp-1 is not healthy. Replacing kubehenge-cp-2 now would cost etcd its quorum"},
		"the old VM still runs":   {[]bool{true, true, true}, "kubehenge-cp-2 still runs. Power off gone before replacing it"},
		"the others are healthy":  {[]bool{true, true, false}, ""},
	} {
		a := appliedOn(t, &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{
			{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "b", Name: "kubehenge-cp-1"},
		}})
		a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return etcdOf(c.health...), true, nil }
		next := threeNodes("a", "b", "d")
		if err := a.writeConfig(next, VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}); err != nil {
			t.Fatal(err)
		}
		if err := a.Apply(next, []string{"a", "b", ""}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		j := waitFor(t, a)
		_, err := os.Stat(filepath.Join(a.Dir, "state-rm"))
		if removed := err == nil; removed != (c.want == "") || !strings.Contains(j.Error, c.want) {
			t.Errorf("%s: job %s %q, removed %v", name, j.State, j.Error, removed)
		}
	}
}

func TestANodeListThatNamesAGoneNodeIsRefused(t *testing.T) {
	t.Parallel()
	a := appliedOn(t, &fakeReads{members: []string{"a", "b", "d"}})
	err := a.Apply(threeNodes("a", "b", "gone"), []string{"a", "b", ""}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	if j.State == "succeeded" || !strings.Contains(j.Error, "node gone is no longer in the Proxmox VE cluster. Choose the node that replaces it") {
		t.Errorf("job %s: %v", j.State, j.Log)
	}
	if _, err = os.Stat(filepath.Join(a.Dir, "state-rm")); err == nil {
		t.Error("the state was changed")
	}
}

func TestTheStateIsKeptWhereAVMLivesOnAMember(t *testing.T) {
	t.Parallel()
	a := appliedOn(t, &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{{VMID: 102, Node: "d", Name: "kubehenge-cp-2"}}})
	if err := a.Apply(threeNodes("a", "b", "d"), []string{"a", "b", "d"}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	if _, err := os.Stat(filepath.Join(a.Dir, "state-rm")); err == nil {
		t.Error("a VM that lives on a member was forgotten")
	}
}

func volumeDiskOnAMover() *fakeReads {
	return &fakeReads{
		members: []string{"a", "b", "c", "d"}, disks: []string{"local-lvm:vm-102-disk-0", "local-lvm:vm-9-disk-1"},
		vms:    []pve.Member{{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "b", Name: "kubehenge-cp-1"}, {VMID: 102, Node: "a", Name: "kubehenge-cp-2"}},
		stores: []pve.Storage{{Storage: "local-lvm", Node: "a"}},
	}
}

func moveOffA(t *testing.T, a *Appliance) {
	t.Helper()
	if err := a.Apply(threeNodes("a", "b", "d"), []string{"a", "b", "a"}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func shortenMoveDisk(t *testing.T, limit time.Duration) {
	t.Helper()
	poll, was := moveDiskPoll, moveDiskWait
	moveDiskPoll, moveDiskWait = time.Millisecond, limit
	t.Cleanup(func() { moveDiskPoll, moveDiskWait = poll, was })
}

func TestAMoveWaitsForAVolumesDiskToLeave(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, time.Minute)
	reads := volumeDiskOnAMover()
	reads.detachedAfter = 2
	a := appliedOn(t, reads)
	moveOffA(t, a)
	j := waitFor(t, a)
	log := strings.Join(j.Log, "\n")
	if strings.Count(log, "Waiting for the backup to finish. kubehenge-cp-2 moves") != 1 || !strings.Contains(log, "Moving kubehenge-cp-2 to d while it runs") {
		t.Errorf("job %s: %s: %v", j.State, j.Error, j.Log)
	}
}

func TestAMemberWithAVolumesDiskDoesNotMove(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, 50*time.Millisecond)
	a := appliedOn(t, volumeDiskOnAMover())
	moveOffA(t, a)
	if j := waitFor(t, a); j.State == "succeeded" || !strings.Contains(j.Error, "kubehenge-cp-2 holds a volume's disk. Try again when the backup is done") {
		t.Errorf("job %s: %v", j.State, j.Log)
	}
}

func TestAMoveIsCheckedAgainRightBeforeItIsApplied(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, 50*time.Millisecond)
	reads := volumeDiskOnAMover()
	foreign := reads.disks
	reads.disks = foreign[:1]
	reads.afterFirstCheck = func(f *fakeReads) { f.disks = foreign }
	a := appliedOn(t, reads)
	before := len(applies(t, a))
	moveOffA(t, a)
	j := waitFor(t, a)
	if j.State == "succeeded" || !strings.Contains(j.Error, "kubehenge-cp-2 holds a volume's disk") || len(applies(t, a)) != before {
		t.Errorf("job %s: %q, %d applies, %d before: %v", j.State, j.Error, len(applies(t, a)), before, j.Log)
	}
}

func TestAMoveIsPlannedAgainAfterItWaitedForAVolumesDisk(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, time.Minute)
	reads := volumeDiskOnAMover()
	foreign := reads.disks
	reads.disks, reads.detachedAfter = foreign[:1], 2
	reads.afterFirstCheck = func(f *fakeReads) { f.disks = foreign }
	a := appliedOn(t, reads)
	before := tofuRuns(t, a, "plan")
	moveOffA(t, a)
	j := waitFor(t, a)
	if plans := tofuRuns(t, a, "plan") - before; j.State != "succeeded" || plans != 2 || strings.Count(strings.Join(j.Log, "\n"), "Moving kubehenge-cp-2 to d while it runs") != 1 {
		t.Errorf("job %s: %q, %d plans: %v", j.State, j.Error, plans, j.Log)
	}
}

func TestAMoveGoesOnWhenItCannotBeCheckedAgain(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, 50*time.Millisecond)
	reads := volumeDiskOnAMover()
	reads.disks = reads.disks[:1]
	reads.afterFirstCheck = func(f *fakeReads) { f.diskErr = errors.New("500 Internal Server Error") }
	a := appliedOn(t, reads)
	before := len(applies(t, a))
	moveOffA(t, a)
	j := waitFor(t, a)
	if j.State != "succeeded" || len(applies(t, a)) != before+1 || strings.Count(strings.Join(j.Log, "\n"), "could not be checked again") != 1 {
		t.Errorf("job %s: %q: %v", j.State, j.Error, j.Log)
	}
}

func TestALostNodeIsMadeAgainWhileAMoveIsPending(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, 50*time.Millisecond)
	reads := volumeDiskOnAMover()
	reads.disks = reads.disks[:1]
	rejoined := reads.vms
	reads.vms = []pve.Member{rejoined[0], rejoined[2]}
	reads.afterSecondCheck = func(f *fakeReads) { f.vms = rejoined }
	a := appliedOn(t, reads)
	a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return etcdOf(true, false, true), true, nil }
	before := len(applies(t, a))
	moveOffA(t, a)
	j := waitFor(t, a)
	log := strings.Join(j.Log, "\n")
	if j.State != "succeeded" || len(applies(t, a)) != before+2 || !strings.Contains(log, "Making kubehenge-cp-1 again") || strings.Count(log, "Moving kubehenge-cp-2 to d while it runs") != 1 {
		t.Errorf("job %s: %q: %v", j.State, j.Error, j.Log)
	}
}

func TestAnApplyRunAgainAfterTheMoveIsNotCheckedAgain(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, 50*time.Millisecond)
	reads := volumeDiskOnAMover()
	reads.disks = reads.disks[:1]
	reads.afterSecondCheck = func(f *fakeReads) {
		f.vms = []pve.Member{f.vms[0], f.vms[1], {VMID: 102, Node: "d", Name: "kubehenge-cp-2"}}
		f.members = []string{"a", "c", "d"}
	}
	a := appliedOn(t, reads)
	a.stallPause = time.Millisecond
	if err := os.WriteFile(filepath.Join(a.Dir, "stalls"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := threeNodes("a", "b", "d")
	s.ControllerImage = "stall"
	if err := a.Apply(s, []string{"a", "b", "a"}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" || !strings.Contains(strings.Join(j.Log, "\n"), "Running again in") {
		t.Errorf("job %s: %q: %v", j.State, j.Error, j.Log)
	}
}

func tofuRuns(t *testing.T, a *Appliance, command string) int {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(a.Dir, "fake-tofu.log"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(log), `"args":["`+command+`"`)
}

func applies(t *testing.T, a *Appliance) []string {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(a.Dir, "fake-tofu.log"))
	if err != nil {
		t.Fatal(err)
	}
	var run []string
	for line := range strings.Lines(string(log)) {
		if strings.Contains(line, `"args":["apply"`) && !strings.Contains(line, "-target=") {
			run = append(run, line)
		}
	}
	return run
}

func TestCancelEndsTheWaitForAVolumesDisk(t *testing.T) { //nolint:paralleltest // shortens package variables
	shortenMoveDisk(t, time.Hour)
	a := appliedOn(t, volumeDiskOnAMover())
	moveOffA(t, a)
	waitUntil(t, func() bool {
		return strings.Contains(strings.Join(a.Current().Log, "\n"), "Waiting for the backup to finish.")
	})
	if err := a.Cancel("admin@pve"); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); !strings.Contains(j.Error, ErrCancelled.Error()) || strings.Contains(strings.Join(j.Log, "\n"), "Moving kubehenge-cp-2") {
		t.Errorf("job %s: %s: %v", j.State, j.Error, j.Log)
	}
}

func TestHandMovedMembersAreNoMoveWhileTheListIsUnchanged(t *testing.T) {
	t.Parallel()
	same := threeNodes("a", "b", "c")
	if err := same.KeepsFixed(threeNodes("a", "b", "c"), []string{"a", "a", "a"}); err != nil {
		t.Errorf("VMs moved by HA under an unchanged list: %v", err)
	}
}

func TestMembersMissingFromTheRunAreCountedWithTheForgottenOnes(t *testing.T) {
	t.Parallel()
	a := appliedOn(t, &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}}})
	if err := a.Apply(threeNodes("a", "b", "d"), []string{"a", "b", ""}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State == "succeeded" || !strings.Contains(j.Error, "etcd has lost its majority") {
		t.Errorf("job %s: %v", j.State, j.Log)
	}
	if _, err := os.Stat(filepath.Join(a.Dir, "state-rm")); err == nil {
		t.Error("the state was changed")
	}
}

func TestTheStateIsLeftAloneWhileTheLeaseRefusesTheRun(t *testing.T) {
	t.Parallel()
	a, _ := leased(t, 3)
	if err := a.setLocalGeneration(2); err != nil {
		t.Fatal(err)
	}
	stateOn(t, a)
	if err := os.WriteFile(filepath.Join(a.Dir, "state-pushed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.Reads = &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "b", Name: "kubehenge-cp-1"}}}
	if err := a.Apply(threeNodes("a", "b", "d"), []string{"a", "b", ""}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.Stale == nil {
		t.Fatalf("the lease did not refuse: %s %v", j.State, j.Log)
	}
	if _, err := os.Stat(filepath.Join(a.Dir, "state-rm")); err == nil {
		t.Error("a stale run forgot entries of the state")
	}
}

func TestAReplacedMembersStaleVMOnARemovedNodeDoesNotWin(t *testing.T) {
	t.Parallel()
	stale := pve.Member{VMID: 102, Node: "gone", Name: "kubehenge-cp-2"}
	live := pve.Member{VMID: 103, Node: "d", Name: "kubehenge-cp-2"}
	for name, vms := range map[string][]pve.Member{"stale last": {live, stale}, "stale first": {stale, live}} {
		if got, want := Placement(vms, []string{"a", "d"}, 3), []string{"", "", "d"}; !slices.Equal(got, want) {
			t.Errorf("%s: placed %q, want %q", name, got, want)
		}
		if got := VMNodes(vms, []string{"a", "d"}, 3); got[2] != "d" {
			t.Errorf("%s: the VM nodes %q", name, got)
		}
	}
}

func TestARerunAfterAKillBetweenTheNewVMAndTheSavedSettingsFinishes(t *testing.T) {
	t.Parallel()
	reads := &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{
		{VMID: 100, Node: "a", Name: "kubehenge-cp-0"},
		{VMID: 101, Node: "b", Name: "kubehenge-cp-1"},
		{VMID: 103, Node: "d", Name: "kubehenge-cp-2"},
		{VMID: 102, Node: "gone", Name: "kubehenge-cp-2"},
	}}
	a := appliedOn(t, reads)
	a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return etcdOf(true, true, true), true, nil }
	if err := a.Apply(threeNodes("a", "b", "d"), []string{"a", "b", "d"}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Errorf("job %s: %q", j.State, j.Error)
	}
}

func TestGrowingWhileChangingTheNodesIsCountedOverTheSavedMembers(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	if err := a.Apply(settings("a"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	<-ready
	a.Reads = &fakeReads{members: []string{"a", "b", "c"}, vms: []pve.Member{{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}}}
	a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return etcdOf(true), true, nil }
	if err := a.Apply(threeNodes("a", "b", "c"), []string{"a"}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Errorf("job %s: %q", j.State, j.Error)
	}
}

func TestAChangeOfNodesWithNoEtcdReadNamesTheCure(t *testing.T) {
	t.Parallel()
	reads := &fakeReads{members: []string{"a", "b", "d"}, vms: []pve.Member{
		{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "b", Name: "kubehenge-cp-1"},
	}}
	a := appliedOn(t, reads)
	a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return provisioner.EtcdSet{}, false, nil }
	if err := a.Apply(threeNodes("a", "b", "d"), []string{"a", "b", ""}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State == "succeeded" || !strings.Contains(j.Error, EtcdUnread) {
		t.Errorf("job %s: %q", j.State, j.Error)
	}
	if _, err := os.Stat(filepath.Join(a.Dir, "state-rm")); err == nil {
		t.Error("the state was changed")
	}
}

func TestTheRunRepeatsTheRulesTheRequestMet(t *testing.T) {
	t.Parallel()
	vms := []pve.Member{{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "a", Name: "kubehenge-cp-1"}, {VMID: 102, Node: "c", Name: "kubehenge-cp-2"}}
	handMoved := []pve.Member{{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "a", Name: "kubehenge-cp-1"}, {VMID: 102, Node: "a", Name: "kubehenge-cp-2"}}
	for name, c := range map[string]struct {
		reads *fakeReads
		next  *Settings
		want  string
	}{
		"a second move since the request": {&fakeReads{members: []string{"a", "b", "c"}, vms: handMoved}, threeNodes("a", "b", "c"), "One management node moves at a time."},
		"the host went offline":           {&fakeReads{members: []string{"a", "b", "c"}, vms: vms, nodes: []pve.Node{{Node: "a"}, {Node: "b", Online: true}, {Node: "c", Online: true}}}, threeNodes("a", "b", "c"), "node a is offline"},
		"no right to migrate":             {&fakeReads{members: []string{"a", "b", "c"}, vms: vms, noMigrate: true}, threeNodes("a", "b", "c"), "needs VM.Migrate"},
	} {
		a, ready := newAppliance(t)
		if err := a.Apply(threeNodes("a", "a", "c"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
			t.Fatal(err)
		}
		waitFor(t, a)
		<-ready
		a.Reads = c.reads
		if err := a.Apply(c.next, []string{"a", "a", "c"}, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if j := waitFor(t, a); j.State == "succeeded" || !strings.Contains(j.Error, c.want) {
			t.Errorf("%s: job %s: %q", name, j.State, j.Error)
		}
	}
}

func TestOfflineHostRefusesANodeThatIsListedButDown(t *testing.T) {
	t.Parallel()
	vms := []pve.Member{{VMID: 100, Node: "a", Name: "kubehenge-cp-0"}, {VMID: 101, Node: "b", Name: "kubehenge-cp-1"}}
	reads := &fakeReads{nodes: []pve.Node{{Node: "a", Online: true}, {Node: "b"}}}
	next := threeNodes("a", "d", "c")
	if err := OfflineHost(t.Context(), reads, ticket(), next, vms, []string{"a", "b", "d"}, false); err == nil || !strings.Contains(err.Error(), "node b is offline") {
		t.Errorf("a member node that is down: %v", err)
	}
	if err := OfflineHost(t.Context(), reads, ticket(), next, vms, []string{"a", "d"}, false); err != nil {
		t.Errorf("a node removed from the cluster: %v", err)
	}
	if err := OfflineHost(t.Context(), &fakeReads{nodes: []pve.Node{{Node: "a", Online: true}}}, ticket(), next, vms, nil, true); err == nil || !strings.Contains(err.Error(), "needs Sys.Audit on /") {
		t.Errorf("an unreadable cluster: %v", err)
	}
}
