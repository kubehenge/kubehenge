package templates

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuildTagsAndLines(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	at := time.Date(2026, 10, 18, 1, 2, 3, 0, time.FixedZone("CEST", 2*60*60))
	build, err := line.Build(at)
	if err != nil {
		t.Fatal(err)
	}
	if build.Name != "kubehenge-rke2-almalinux-10-build-202610172302" || build.LineName != line.Name || !slices.Contains(build.Tags, "build-202610172302") {
		t.Fatalf("build %+v", build)
	}
	got, built := BuildOf(build.Tags)
	if !built || !got.Equal(at.Truncate(time.Minute)) || !slices.Equal(LineOf(build.Tags), line.Tags) || LineKey(build.Tags) != strings.Join(line.Tags, ";") {
		t.Errorf("build of %v: %s, %v", build.Tags, got, built)
	}
	if _, err = build.Build(at); err == nil {
		t.Error("a build was built again")
	}
	talos, err := Plan(&Request{Distribution: Talos})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := talos.Build(at); err == nil || talos.Refreshed() {
		t.Error("a Talos template has builds")
	}
}

func buildVM(t *testing.T, line *Template, vmid int, at time.Time) map[string]any {
	t.Helper()
	b, err := line.Build(at)
	if err != nil {
		t.Fatal(err)
	}
	return template(vmid, b.Name, strings.Join(b.Tags, ";"), testPool)
}

func TestEnsureKeepsTheNewestBuild(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	older, newer := buildVM(t, &line, 101, day(1)), buildVM(t, &line, 102, day(8))
	kubeadm, err := Plan(&Request{Distribution: Kubeadm, KubernetesVersion: "v1.36.5"})
	if err != nil {
		t.Fatal(err)
	}
	other := buildVM(t, &kubeadm, 103, day(15))
	b := &Builder{Client: clusterVMs(t, older, newer, other), Pool: testPool}
	builds, err := b.Builds(t.Context(), &line)
	if err != nil || len(builds) != 2 || builds[0].Resource.VMID != 102 || !builds[1].At.Equal(day(1)) {
		t.Fatalf("builds %v, %v", builds, err)
	}
	if id, err := b.Ensure(t.Context(), &line, day(20)); err != nil || id != 102 {
		t.Errorf("Ensure gave %d, %v; want the newest build, 102", id, err)
	}
}

func TestNewBuildKeepsTheCPUTypeOfTheNewest(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	older, newer := buildVM(t, &line, 101, day(1)), buildVM(t, &line, 102, day(8))
	configs := configsOf(older, newer)
	configs[101]["cpu"] = "x86-64-v3"
	configs[102]["cpu"] = "host"
	b := &Builder{Client: (&fakeCluster{t: t, views: [][]map[string]any{{older, newer}}, configs: configs}).client(), Pool: testPool}
	next, err := line.Build(day(15))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		builder string
		t       *Template
		want    string
	}{
		{"a new build", "", &next, "host"},
		{"a line's first", "", &line, DefaultCPUType},
		{"one the builder is told", "x86-64-v4", &next, "x86-64-v4"},
	} {
		b.Hardware.CPUType = c.builder
		if got, err := b.hardware(t.Context(), c.t); err != nil || got.CPUType != c.want {
			t.Errorf("%s: CPU type %q, %v; want %q", c.name, got.CPUType, err, c.want)
		}
	}
	delete(configs[102], "cpu")
	b.Hardware.CPUType = ""
	if got, err := b.hardware(t.Context(), &next); err != nil || got.CPUType != "kvm64" {
		t.Errorf("after a build without a CPU type: %q, %v; want Proxmox VE's default", got.CPUType, err)
	}
}

func TestNewBuildKeepsTheHardwareOfTheNewest(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	yes, no := true, false
	older, newer := buildVM(t, &line, 101, day(1)), buildVM(t, &line, 102, day(8))
	configs := configsOf(older, newer)
	configs[102]["cpu"] = "Haswell"
	configs[102]["description"] = Notes(templateDescription, Hardware{CPUType: "Haswell", Discard: true, IOThread: true, NUMA: true}, nil)
	b := &Builder{Client: (&fakeCluster{t: t, views: [][]map[string]any{{older, newer}}, configs: configs}).client(), Pool: testPool}
	next, err := line.Build(day(15))
	if err != nil {
		t.Fatal(err)
	}
	k3s, err := Plan(&Request{Distribution: K3s, NodeOS: DefaultNodeOS})
	if err != nil {
		t.Fatal(err)
	}
	k3sBuild, err := k3s.Build(day(15))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		choice HardwareChoice
		t      *Template
		want   Hardware
	}{
		{"a line with no build takes the pool's newest", HardwareChoice{}, &k3sBuild, Hardware{CPUType: "Haswell", Discard: true, IOThread: true, NUMA: true}},
		{"a new build copies the newest", HardwareChoice{}, &next, Hardware{CPUType: "Haswell", Discard: true, IOThread: true, NUMA: true}},
		{"a choice overrides options", HardwareChoice{SSD: &yes, NUMA: &no}, &next, Hardware{CPUType: "Haswell", SSD: true, Discard: true, IOThread: true}},
		{"a line's first takes the defaults", HardwareChoice{}, &line, DefaultHardware(DefaultCPUType)},
		{"a line's first takes a choice too", HardwareChoice{IOThread: &yes, Discard: &no}, &line, Hardware{CPUType: DefaultCPUType, SSD: true, IOThread: true}},
	} {
		b.Hardware = c.choice
		if got, err := b.hardware(t.Context(), c.t); err != nil || got != c.want {
			t.Errorf("%s: hardware %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
	b.Hardware = HardwareChoice{CPUType: "x86-64-v5"}
	if _, err := b.hardware(t.Context(), &next); err == nil {
		t.Error("an unknown CPU type was accepted")
	}
}

func TestRemoveLeftoversLeavesABuildUnderWay(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	now := time.Date(2026, 10, 18, 6, 0, 0, 0, time.UTC)
	vm := func(vmid int, at time.Time, made time.Duration) map[string]any {
		b, err := line.Build(at)
		if err != nil {
			t.Fatal(err)
		}
		v := template(vmid, b.Name, "kubehenge;kubehenge-building", testPool)
		v["template"] = 0
		v["meta"] = fmt.Sprintf("creation-qemu=10.0.2,ctime=%d", now.Add(-made).Unix())
		return v
	}
	stale, underWay := vm(101, now.Add(-5*time.Hour), 5*time.Hour), vm(102, now.Add(-time.Hour), time.Hour)
	finished := buildVM(t, &line, 103, now.Add(-24*time.Hour))
	finished["meta"] = fmt.Sprintf("ctime=%d", now.Add(-24*time.Hour).Unix())
	// Left by a run that stopped between creating the VM and tagging it.
	untagged := vm(104, now.Add(-4*time.Hour), 4*time.Hour)
	untagged["tags"] = ""
	configs := configsOf(stale, underWay, finished, untagged)
	for _, v := range []map[string]any{stale, underWay, finished, untagged} {
		vmid, ok := v["vmid"].(int)
		if !ok {
			t.Fatalf("VM %v has no VM ID", v)
		}
		configs[vmid]["meta"] = v["meta"]
	}
	f := &fakeCluster{t: t, views: [][]map[string]any{{stale, underWay, finished, untagged}}, configs: configs, nodeTime: now}
	b := &Builder{Client: f.client(), Pool: testPool}
	removed, err := b.RemoveLeftovers(t.Context(), &line, 3*time.Hour, now)
	if err != nil || !slices.Equal(removed, []int{101, 104}) || !slices.Equal(f.deletedVMs(), []int{101, 104}) {
		t.Errorf("removed %v (deleted %v), %v; want the stale VMs 101 and 104 alone", removed, f.deletedVMs(), err)
	}
}

// A Talos template has one name for every build, so a run that died leaves an unfinished VM
// that checkNotInProgress would refuse for good.
func TestRemoveLeftoversClearsAnUnfinishedTalosTemplate(t *testing.T) {
	t.Parallel()
	line, err := Plan(&Request{Distribution: Talos, TalosVersion: "v1.14.4"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 18, 6, 0, 0, 0, time.UTC)
	vm := func(vmid int, made time.Duration) map[string]any {
		v := template(vmid, line.Name, "kubehenge;kubehenge-building", testPool)
		v["template"] = 0
		v["meta"] = fmt.Sprintf("ctime=%d", now.Add(-made).Unix())
		return v
	}
	stale, underWay := vm(101, 5*time.Hour), vm(102, time.Hour)
	configs := configsOf(stale, underWay)
	configs[101]["meta"], configs[102]["meta"] = stale["meta"], underWay["meta"]
	f := &fakeCluster{t: t, views: [][]map[string]any{{stale, underWay}}, configs: configs, nodeTime: now}
	b := &Builder{Client: f.client(), Pool: testPool}
	removed, err := b.RemoveLeftovers(t.Context(), &line, 3*time.Hour, now)
	if err != nil || !slices.Equal(removed, []int{101}) || !slices.Equal(f.deletedVMs(), []int{101}) {
		t.Errorf("removed %v (deleted %v), %v; want the stale VM 101 alone", removed, f.deletedVMs(), err)
	}
}

// The VM's creation time is the node's clock. A node three hours behind the caller makes a build
// that has run for an hour look four hours old to it, so the node's own clock times it.
func TestRemoveLeftoversTimesABuildByTheNodesClock(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	now := time.Date(2026, 10, 18, 6, 0, 0, 0, time.UTC)
	nodeNow := now.Add(-3 * time.Hour)
	b, err := line.Build(now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	v := template(101, b.Name, "kubehenge;kubehenge-building", testPool)
	v["template"] = 0
	v["meta"] = fmt.Sprintf("creation-qemu=10.0.2,ctime=%d", nodeNow.Add(-time.Hour).Unix())
	configs := configsOf(v)
	configs[101]["meta"] = v["meta"]
	f := &fakeCluster{t: t, views: [][]map[string]any{{v}}, configs: configs, nodeTime: nodeNow}
	removed, err := (&Builder{Client: f.client(), Pool: testPool}).RemoveLeftovers(t.Context(), &line, 3*time.Hour, now)
	if err != nil || len(removed) != 0 || len(f.deletedVMs()) != 0 {
		t.Errorf("removed %v (deleted %v), %v; want the build under way left alone", removed, f.deletedVMs(), err)
	}
}

// Proxmox VE refuses tags on a new VM to a builder whose rights come from the template pool alone,
// so the VM is created in the pool without them and tagged as a build under way once it is there.
func TestANewVMIsTaggedOnceInThePool(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	build, err := line.Build(time.Date(2026, 10, 18, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	// The second recipe is a Talos bake, which writes the template's disk and never boots it.
	for _, tc := range []struct {
		name   string
		recipe *Recipe
		disk   int
	}{
		{"the node image", &Recipe{Image: &NodeImageBoot{}, DiskGiB: 12, BuilderDiskGiB: 20, MemoryMiB: 4096}, 12},
		{"a disk written and never booted", &Recipe{DiskGiB: 5, BuilderDiskGiB: 20, MemoryMiB: 4096}, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeCluster{t: t, views: [][]map[string]any{{}}, configs: map[int]map[string]any{}}
			b := &Builder{Client: f.client(), Pool: testPool, Storage: "local-lvm"}
			ctx := t.Context()
			node, err := b.Client.Node(ctx, "pve1")
			if err != nil {
				t.Fatal(err)
			}
			if err = b.createVM(ctx, node, 104, &build, "local:import/almalinux.qcow2", DefaultHardware(DefaultCPUType), tc.recipe); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			created := slices.Clone(f.created)
			f.mu.Unlock()
			if len(created) != 1 || created[0]["pool"] != testPool || created[0]["name"] != build.Name {
				t.Fatalf("created %v; want one VM named %s in %s", created, build.Name, testPool)
			}
			// The template's own disk starts empty, and the family's image boots beside it.
			if created[0]["scsi0"] != fmt.Sprintf("local-lvm:%d,backup=0,discard=on,ssd=1", tc.disk) ||
				created[0]["scsi1"] != "local-lvm:0,import-from=local:import/almalinux.qcow2,backup=0,discard=on,ssd=1" ||
				created[0]["boot"] != "order=scsi1" || fmt.Sprint(created[0]["memory"]) != "4096" {
				t.Errorf("created %v", created[0])
			}
			if tags, given := created[0]["tags"]; given {
				t.Errorf("the VM was created with the tags %v", tags)
			}
			vm, err := node.VirtualMachine(ctx, 104)
			if err != nil {
				t.Fatal(err)
			}
			if err = markBuilding(ctx, vm); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			tags := f.configs[104]["tags"]
			f.mu.Unlock()
			if tags != "kubehenge;kubehenge-building" {
				t.Errorf("tags %v; want those of a build under way", tags)
			}
		})
	}
}

// A VM in the template pool that is not tagged yet may be a build another run has just created.
func TestCheckNotInProgressSeesABuildNotTaggedYet(t *testing.T) {
	t.Parallel()
	line, _ := rke2(t)
	build, err := line.Build(time.Date(2026, 10, 18, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	created := template(104, build.Name, "", testPool)
	created["template"] = 0
	b := &Builder{Client: clusterVMs(t, created), Pool: testPool}
	if err := b.checkNotInProgress(t.Context(), &line); err == nil || !strings.Contains(err.Error(), "already named") {
		t.Errorf("checkNotInProgress gave %v; want the build just created refused", err)
	}
}
