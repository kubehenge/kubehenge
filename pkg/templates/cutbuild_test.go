package templates

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/luthermonson/go-proxmox"
)

// A create cut off while Proxmox VE goes on making the VM leaves an untagged VM that would refuse
// the next build, so the build removes it as it does any other failure.
func TestCreateRemovesTheVMACutOffCreateMade(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{false, true} {
		h := newBakeHost(t)
		h.failing = "qmcreate"
		b, tmpl, _ := talosBuilder(t, h)
		b.KeepOnFailure = keep

		if _, err := b.Create(t.Context(), &tmpl); err == nil || !strings.Contains(err.Error(), "qmcreate went wrong") {
			t.Fatalf("keep %v: Create gave %v; want the create's failure", keep, err)
		}
		h.mu.Lock()
		_, left := h.vms[101]
		h.mu.Unlock()
		if left != keep {
			t.Errorf("keep %v: VM 101 left %v after steps %v", keep, left, h.steps())
		}
	}
}

// A VM under the ID that is not the build's own is not removed.
func TestCreateLeavesAVMOfAnotherNameWhenItsCreateFails(t *testing.T) {
	t.Parallel()
	h := newBakeHost(t)
	b, tmpl, _ := talosBuilder(t, h)
	h.vms[101] = map[string]any{"name": "someone-else"}
	node, err := b.Client.Node(t.Context(), "pve1")
	if err != nil {
		t.Fatal(err)
	}
	b.discardCut(t.Context(), node, 101, tmpl.Name)
	if _, left := h.vms[101]; !left {
		t.Errorf("the VM of another name was removed: %v", h.steps())
	}
}

// A task status that cannot be read for a moment, as when the network drops, does not end a build.
func TestCreateGoesOnWhenATaskStatusFailsToRead(t *testing.T) {
	t.Parallel()
	h := newBakeHost(t)
	h.pingFails = 2
	b, tmpl, _ := talosBuilder(t, h)

	vmid, err := b.Create(t.Context(), &tmpl)
	if err != nil || vmid != 101 {
		t.Fatalf("Create gave %d, %v; want VM 101 after the status read failed twice", vmid, err)
	}
}

// A VM removed after a kill during its bake takes the cloud-init ISO the bake left with it.
func TestDiscardRemovesTheSeedAKilledBakeLeft(t *testing.T) {
	t.Parallel()
	h := newBakeHost(t)
	b, _, _ := talosBuilder(t, h)
	h.vms[101] = map[string]any{"name": "kubehenge-talos"}
	seed := "local:iso/" + fmt.Sprintf(proxmox.UserDataISOFormat, 101)
	h.volumes = []string{seed}
	node, err := b.Client.Node(t.Context(), "pve1")
	if err != nil {
		t.Fatal(err)
	}
	vm, err := node.VirtualMachine(t.Context(), 101)
	if err != nil {
		t.Fatal(err)
	}
	b.discard(t.Context(), node, vm)
	if slices.Contains(h.volumes, seed) {
		t.Errorf("the seed is left after steps %v", h.steps())
	}
}
