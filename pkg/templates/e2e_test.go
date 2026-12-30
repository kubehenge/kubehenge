//go:build e2e

// End-to-end test of the templates on a Proxmox VE host.

package templates

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func env(t *testing.T, name, fallback string) string {
	t.Helper()
	if v := os.Getenv(name); v != "" {
		return v
	}
	if fallback == "" {
		t.Fatalf("%s must be set", name)
	}
	return fallback
}

var TalosPinsForE2E map[string]TalosPin

func e2eBuilder(t *testing.T) *Builder {
	t.Helper()
	client, err := pve.Connect(pve.Config{
		URL:    env(t, "KUBEHENGE_PROXMOX_URL", ""),
		Token:  env(t, "KUBEHENGE_PROXMOX_TOKEN", ""),
		CAFile: os.Getenv("KUBEHENGE_PROXMOX_CA"),
	})
	if err != nil {
		t.Fatal(err)
	}
	b := &Builder{
		Client:        client,
		Sources:       DefaultSources(TalosPinsForE2E),
		Node:          env(t, "KUBEHENGE_E2E_NODE", ""),
		Storage:       env(t, "KUBEHENGE_E2E_STORAGE", "local-lvm"),
		ImportStorage: env(t, "KUBEHENGE_E2E_IMPORT_STORAGE", "local"),
		Pool:          os.Getenv("KUBEHENGE_E2E_POOL"),
		Log:           t.Logf,
	}
	return b
}

//nolint:paralleltest // serial on purpose, as above
func TestTemplatesEndToEnd(t *testing.T) {
	b := e2eBuilder(t)
	kubernetes := env(t, "KUBEHENGE_E2E_KUBERNETES_VERSION", "v1.37.1")
	nodeOSes := AvailableNodeOSes()
	talos := NewestOfEachMinor(slices.Collect(maps.Keys(TalosPinsForE2E)))
	if len(talos) == 0 {
		t.Fatal("TalosPinsForE2E holds no pins")
	}
	switch part := os.Getenv("KUBEHENGE_E2E_TEMPLATES_PART"); part {
	case "":
	case "talos":
		nodeOSes = nil
	case "os-a":
		talos, nodeOSes = nil, nodeOSes[:(len(nodeOSes)+1)/2]
	case "os-b":
		talos, nodeOSes = nil, nodeOSes[(len(nodeOSes)+1)/2:]
	default:
		t.Fatalf("KUBEHENGE_E2E_TEMPLATES_PART %q is none of talos, os-a and os-b", part)
	}
	requests := make([]Request, 0, len(talos)+len(nodeOSes))
	for _, release := range talos {
		requests = append(requests, Request{Distribution: Talos, TalosVersion: release})
	}
	for _, o := range nodeOSes {
		nodeOS, err := ParseNodeOS(o)
		if err != nil {
			t.Fatal(err)
		}
		if nodeOS.FIPS {
			requests = append(requests, Request{Distribution: RKE2, NodeOS: nodeOS})
		} else {
			requests = append(requests, Request{Distribution: Kubeadm, NodeOS: nodeOS, KubernetesVersion: kubernetes})
		}
	}
	for _, req := range requests {
		name := string(req.Distribution)
		if req.Distribution == Talos {
			name += "/" + req.TalosVersion
		} else {
			name += "/" + req.NodeOS.String()
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			tmpl, err := Plan(&req)
			if err != nil {
				t.Fatal(err)
			}
			if tmpl.Bake != nil {
				if err = b.checkCPU(ctx, tmpl.Bake.NodeOS); err != nil {
					t.Skip(err)
				}
			}
			if tmpl.Refreshed() {
				if tmpl, err = tmpl.Build(time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = b.Delete(ctx, &tmpl); err != nil {
				t.Fatal(err)
			}

			retry := Retry{Log: b.Log}
			vmid, err := retry.Do(ctx, tmpl.Name, func(ctx context.Context) (int, error) { return b.Create(ctx, &tmpl) })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, derr := b.Delete(context.Background(), &tmpl); derr != nil {
					t.Errorf("deleting the template: %v", derr)
				}
				assertNoLeftovers(t, b)
			})
			assertTemplateShape(t, b, vmid, &tmpl)

			again, err := b.Create(ctx, &tmpl)
			if err != nil || again != vmid {
				t.Fatalf("a second create gave VM %d, %v; want the existing %d", again, err, vmid)
			}

			if tmpl.Bake != nil && tmpl.Bake.Distribution != Talos {
				bootClone(t, b, vmid, tmpl.Bake)
			}
		})
	}
}

func assertTemplateShape(t *testing.T, b *Builder, vmid int, tmpl *Template) {
	t.Helper()
	node, err := b.Client.Node(context.Background(), b.Node)
	if err != nil {
		t.Fatal(err)
	}
	vm, err := node.VirtualMachine(context.Background(), vmid)
	if err != nil {
		t.Fatal(err)
	}
	c := vm.VirtualMachineConfig
	if !bool(c.Template) {
		t.Error("not a template")
	}
	if !slices.Equal(ParseTags(c.Tags), tmpl.Tags) {
		t.Errorf("tags %q, want %v", c.Tags, tmpl.Tags)
	}
	if c.Boot != "order=scsi0" {
		t.Errorf("boot %q, want order=scsi0: capmox appends its ISO to it", c.Boot)
	}
	if len(c.Nets) != 0 || len(c.IDEs) != 0 {
		t.Errorf("template has NICs %v or IDE devices %v; capmox adds its own", c.Nets, c.IDEs)
	}
	if c.Cores == nil || *c.Cores != templateCores || int(c.Memory) != templateMemoryMB {
		t.Errorf("template has %v cores and %d MiB, want %d and %d", c.Cores, c.Memory, templateCores, templateMemoryMB)
	}
	if !strings.HasPrefix(c.Agent, "enabled=1") || !strings.Contains(c.Agent, "freeze-fs=0") {
		t.Errorf("guest agent %q, want enabled without a freeze for backups", c.Agent)
	}
	if disk := c.SCSIs[templateDisk]; !strings.Contains(disk, "backup=0") {
		t.Errorf("disk %q, want it left out of backups", disk)
	}
	if !bool(c.OnBoot) {
		t.Error("onboot off: the clones would stay stopped after their host reboots")
	}
}

func bootClone(t *testing.T, b *Builder, template int, bake *Bake) {
	t.Helper()
	ctx := context.Background()
	node, err := b.Client.Node(ctx, b.Node)
	if err != nil {
		t.Fatal(err)
	}
	tvm, err := node.VirtualMachine(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	cloneID, task, err := tvm.Clone(ctx, &proxmox.VirtualMachineCloneOptions{Full: true, Name: "kubehenge-e2e-clone", Storage: b.Storage})
	if err = waitTask(ctx, task, err, 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	vm, err := node.VirtualMachine(ctx, cloneID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.discard(context.Background(), node, vm) })

	task, err = vm.Config(ctx,
		proxmox.VirtualMachineOption{Name: "cores", Value: 2},
		proxmox.VirtualMachineOption{Name: "memory", Value: 2048},
	)
	if err = waitTask(ctx, task, err, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	task, err = vm.ResizeDisk(ctx, "scsi0", "+8G")
	if err = waitTask(ctx, task, err, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if vm, err = node.VirtualMachine(ctx, cloneID); err != nil {
		t.Fatal(err)
	}
	iso, err := b.isoStorage(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	userData := "#cloud-config\nwrite_files:\n  - path: /run/kubehenge-e2e\n    content: clone\n"
	metaData := fmt.Sprintf("instance-id: kubehenge-e2e-%d\nlocal-hostname: kubehenge-e2e-%d\n", cloneID, cloneID)
	seed := map[string]string{"user-data": userData, "meta-data": metaData, "network-config": noNetwork}
	if err = attachSeed(ctx, node, iso, vm, "ide0", seed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = deleteVolume(context.Background(), node.StorageRef(iso), fmt.Sprintf("%s:iso/"+proxmox.UserDataISOFormat, iso, cloneID))
	})

	task, err = vm.Start(ctx)
	if err = waitTask(ctx, task, err, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = vm.WaitForAgent(ctx, 600); err != nil {
		t.Fatal(err)
	}
	checks := append(nodeChecks(bake), [][]string{
		{"test", "-s", "/run/kubehenge-e2e"},
		{"sh", "-c", fmt.Sprintf("test \"$(hostname)\" = kubehenge-e2e-%d", cloneID)},
		{"sh", "-c", fmt.Sprintf("test \"$(cat /var/lib/cloud/data/instance-id)\" = kubehenge-e2e-%d", cloneID)},
		{"sh", "-c", "test -s /etc/machine-id && ! grep -q uninitialized /etc/machine-id"},
		{"sh", "-c", fmt.Sprintf(`. /etc/os-release && test "${ID}" = %q`, osReleaseID[bake.NodeOS.Family])},
		{"sh", "-c", `root=$(findmnt -n -o TARGET /sysroot || echo /); disk=$(lsblk -dbno SIZE /dev/sda); fs=$(df -B1 --output=size "${root}" | tail -n 1); test $((fs * 10)) -gt $((disk * 8))`},
	}...)
	for _, c := range checks {
		if err := b.exec(ctx, vm, c, 20*time.Minute); err != nil {
			t.Error(err)
		}
	}
}

var osReleaseID = map[string]string{almaLinuxName: "almalinux", rockyName: "rocky", leapName: "opensuse-leap"}

func assertNoLeftovers(t *testing.T, b *Builder) {
	t.Helper()
	ctx := context.Background()
	node, err := b.Client.Node(ctx, b.Node)
	if err != nil {
		t.Fatal(err)
	}
	stores := []string{b.ImportStorage}
	if iso, err := b.isoStorage(ctx, node); err == nil {
		stores = append(stores, iso)
	}
	for _, name := range stores {
		s := node.StorageRef(name)
		content, err := s.GetContent(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range content {
			if strings.Contains(c.Volid, "/template-") || strings.Contains(c.Volid, "/user-data-") {
				t.Errorf("left behind on %s: %s", name, c.Volid)
			}
		}
	}
}
