package provisioner

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// holdReason is the reason of the cluster's RemediationHeld after a look, "" when it is not set.
func (f *vmFixture) holdReason(after time.Duration) string {
	f.t.Helper()
	if cond := f.look(after, RemediationHeldCondition); cond != nil {
		return cond.Reason
	}
	return ""
}

func TestALockedVMIsHeldWhileTheLockLasts(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	f.vms(map[int64]string{101: "running", 102: "stopped:backup", 103: "running", 104: "running"})
	if got := f.holdReason(0); got != HeldVMLocked {
		t.Fatalf("locked by a backup: reason %q", got)
	}
	wantHeld(t, f.heldMachines(), heldSecond)
	if got := f.holdReason(10 * time.Minute); got != HeldVMLocked {
		t.Fatalf("still locked after 10 minutes: reason %q", got)
	}
	f.vms(map[int64]string{101: "running", 102: "running", 103: "running", 104: "running"})
	if got := f.holdReason(time.Minute); got != "" {
		t.Fatalf("lock gone: reason %q", got)
	}
	wantHeld(t, f.heldMachines())
}

func TestALockedVMIsReleasedAtTheCap(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	f.vms(map[int64]string{101: "running", 102: "running:migrate", 103: "running", 104: "running"})
	f.holdReason(0)
	wantHeld(t, f.heldMachines(), heldSecond)
	if got := f.holdReason(defaultCeiling - time.Second); got != HeldVMLocked {
		t.Fatalf("before the cap: reason %q", got)
	}
	if got := f.holdReason(time.Second); got != "" {
		t.Fatalf("at the cap: reason %q", got)
	}
	wantHeld(t, f.heldMachines())
}

func TestAStoppedVMIsHeldThenReleasedAtTheCap(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	f.vms(map[int64]string{101: "running", 102: "stopped", 103: "running", 104: "running"})
	f.look(0, VMsCondition)
	wantHeld(t, f.heldMachines(), heldSecond)
	cond := f.look(vmStateGrace, VMsCondition)
	at := f.now.Add(-vmStateGrace).Add(defaultCeiling).UTC().Format(holdClockLayout)
	if cond == nil || !strings.Contains(cond.Message, "replaced at "+at+" unless started") {
		t.Fatalf("condition %+v, want the time %s", cond, at)
	}
	if got := f.holdReason(defaultCeiling - vmStateGrace - time.Second); got != HeldVMStopped {
		t.Fatalf("before the cap: reason %q", got)
	}
	if got := f.holdReason(time.Second); got != "" {
		t.Fatalf("at the cap: reason %q", got)
	}
	wantHeld(t, f.heldMachines())
	cond = f.look(time.Minute, VMsCondition)
	if cond == nil || !strings.Contains(cond.Message, "stopped, replaced unless started") {
		t.Fatalf("after the cap: %+v", cond)
	}
}

func TestAHoldOfAStoppedVMKeepsItsStartAcrossARestart(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	f.vms(map[int64]string{101: "running", 102: "stopped", 103: "running", 104: "running"})
	f.holdReason(0)
	since := f.machine(heldSecond).Annotations[HoldSinceAnnotation]
	f.watch = &VMWatch{
		Client: f.kube, ClassNamespace: "kubehenge-system", WorkloadPool: "kubehenge", Proxmox: f.edit, Events: f.events,
		Now: func() time.Time { return f.now },
	}
	if got := f.holdReason(defaultCeiling - time.Second); got != HeldVMStopped {
		t.Fatalf("restarted before the cap: reason %q", got)
	}
	if got := f.machine(heldSecond).Annotations[HoldSinceAnnotation]; got != since {
		t.Errorf("the start moved from %s to %s", since, got)
	}
	if got := f.holdReason(time.Second); got != "" {
		t.Fatalf("restarted at the cap: reason %q", got)
	}
}

func TestAMachineBeingDeletedIsNotHeld(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	f.deleting()
	f.vms(map[int64]string{101: "running", 102: "stopped", 103: "running", 104: "running"})
	f.holdReason(0)
	if f.held(heldSecond) {
		t.Errorf("%s is being deleted and held", heldSecond)
	}
}

func TestAVMOutsideItsPoolIsNamedAndHeld(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	f.pools[102] = "kubehenge/team-b.web"
	f.render()
	cond := f.look(0, VMLeftPoolCondition)
	want := fmt.Sprintf("VM 102 of web-cp-1 left pool %s for pool kubehenge/team-b.web. Move it back in Proxmox VE.", webPool)
	if cond == nil || cond.Reason != VMLeftPoolReason || cond.Message != want {
		t.Fatalf("condition %+v, want %q", cond, want)
	}
	wantHeld(t, f.heldMachines(), heldSecond)
	if got := f.holdReason(0); got != HeldVMMoved {
		t.Errorf("hold reason %q", got)
	}
	f.pools[102] = webPool
	f.render()
	if cond := f.look(time.Minute, VMLeftPoolCondition); cond != nil {
		t.Fatalf("back in its pool: %+v", cond)
	}
	wantHeld(t, f.heldMachines())
}

func TestAVMInNoPoolIsNamed(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.pools[103] = ""
	f.render()
	cond := f.look(0, VMLeftPoolCondition)
	if cond == nil || !strings.HasPrefix(cond.Message, "VM 103 of web-cp-2 left pool "+webPool+". ") {
		t.Fatalf("condition %+v", cond)
	}
}

func TestAVMTheTokenDoesNotListSaysNothingNew(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.allReady()
	delete(f.states, 102)
	f.render()
	if cond := f.look(0, VMLeftPoolCondition); cond != nil {
		t.Fatalf("a VM that is not listed: %+v", cond)
	}
	wantHeld(t, f.heldMachines())
}

// drift sets the hardware Proxmox VE lists for VM 102 and the hardware its ProxmoxMachine asks for.
func (f *vmFixture) drift(maxcpu, maxmem, maxdisk int64) {
	f.t.Helper()
	pm := proxmoxMachineList()
	if err := f.kube.List(f.t.Context(), pm); err != nil {
		f.t.Fatal(err)
	}
	for i := range pm.Items {
		if pm.Items[i].GetName() != "web-cp-1" {
			continue
		}
		spec := map[string]any{
			"virtualMachineID": int64(102), "numSockets": int64(1), "numCores": int64(2), "memoryMiB": int64(4096),
			"disks": map[string]any{"bootVolume": map[string]any{"sizeGb": int64(30)}},
		}
		if err := unstructured.SetNestedMap(pm.Items[i].Object, spec, "spec"); err != nil {
			f.t.Fatal(err)
		}
		if err := f.kube.Update(f.t.Context(), &pm.Items[i]); err != nil {
			f.t.Fatal(err)
		}
	}
	list := f.pve["/cluster/resources?type=vm"]
	f.pve["/cluster/resources?type=vm"] = strings.Replace(list, `"vmid":102,`, fmt.Sprintf(`"vmid":102,"maxcpu":%d,"maxmem":%d,"maxdisk":%d,`, maxcpu, maxmem, maxdisk), 1)
}

func TestAVMBuiltFromItsSpecShowsNoDrift(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.drift(2, 4096<<20, 30<<30)
	if cond := f.look(0, VMDriftCondition); cond != nil {
		t.Fatalf("a VM that matches: %+v", cond)
	}
}

func TestEachHandChangeToAVMShowsAsDrift(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		cpu, mem, disk int64
		want           string
	}{
		{"cores", 4, 4096 << 20, 30 << 30, "VM 102 of web-cp-1 has 4 cores, its settings give 2."},
		{"memory", 2, 8192 << 20, 30 << 30, "VM 102 of web-cp-1 has 8192 MiB of memory, its settings give 4096."},
		{"disk", 2, 4096 << 20, 50 << 30, "VM 102 of web-cp-1 has a boot disk of 50 GiB, its settings give 30."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newVMFixture(t)
			f.drift(tc.cpu, tc.mem, tc.disk)
			cond := f.look(0, VMDriftCondition)
			if cond == nil || cond.Reason != VMDriftReason || !strings.HasPrefix(cond.Message, tc.want) ||
				!strings.Contains(cond.Message, "lost when the machine is replaced") {
				t.Fatalf("condition %+v, want %q", cond, tc.want)
			}
			wantHeld(t, f.heldMachines())
		})
	}
}

func TestAVMTheTokenDoesNotListShowsNoDrift(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	f.drift(8, 1<<30, 1<<30)
	delete(f.states, 102)
	f.render()
	if cond := f.look(0, VMDriftCondition); cond != nil {
		t.Fatalf("a VM that is not listed: %+v", cond)
	}
}

// copyOf adds a VM template with the tags to the resource list.
func (f *vmFixture) copyOf(vmid int, pool, tags string) {
	f.t.Helper()
	list := f.pve["/cluster/resources?type=vm"]
	entry := fmt.Sprintf(`{"vmid":%d,"name":"tpl","pool":%q,"node":"pve1","type":"qemu","status":"stopped","template":1,"tags":%q}`, vmid, pool, tags)
	f.pve["/cluster/resources?type=vm"] = strings.Replace(list, "[", "["+entry+",", 1)
}

func TestACopyOfATemplateWithItsTagsIsNamed(t *testing.T) {
	t.Parallel()
	f := newVMFixture(t)
	c := &clusterv1.Cluster{}
	if err := f.kube.Get(t.Context(), webKey, c); err != nil {
		t.Fatal(err)
	}
	lines, err := ClusterLines(c)
	if err != nil || len(lines) == 0 {
		t.Fatalf("lines %v: %v", lines, err)
	}
	tags := "kubehenge;" + strings.Join(lines[0], ";")
	if cond := f.look(0, TemplateDuplicateCondition); cond != nil {
		t.Fatalf("no copy: %+v", cond)
	}
	f.copyOf(9000, "templates", tags)
	if cond := f.look(0, TemplateDuplicateCondition); cond != nil {
		t.Fatalf("one template: %+v", cond)
	}
	f.copyOf(9001, "elsewhere", tags+";mine")
	cond := f.look(0, TemplateDuplicateCondition)
	want := "VM templates 9000, 9001 carry the same tags. Remove the tags from the copy in Proxmox VE."
	if cond == nil || cond.Reason != TemplateDuplicateReason || cond.Message != want {
		t.Fatalf("condition %+v, want %q", cond, want)
	}
}
