package templates

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The builder the controller's weekly refresh runs is the one the command line and the interface
// run, and it makes a node OS template the same way: the VM has no network device, and the medium
// the runner made is attached to it and taken off again.
func TestAnImageModeBuildHasNoNetworkDeviceAndTheMedium(t *testing.T) {
	t.Parallel()
	h := newBakeHost(t)
	ctx := t.Context()
	recipe := imageRecipe()
	recipe.Medium = &MediumPlan{}
	recipe.mediumISO = filepath.Join(t.TempDir(), "medium.iso")
	if err := os.WriteFile(recipe.mediumISO, []byte("medium"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := bakeVM(ctx, t, h, recipe)
	if net, ok := h.vms[101]["net0"]; ok {
		t.Fatalf("the build's VM has a network device: %v", net)
	}
	if err := k.finish(ctx); err != nil {
		t.Fatal(err)
	}
	steps := h.steps()
	medium := "local:iso/" + mediumName(k.vm)
	for _, want := range []string{"upload " + medium, "config ide3=" + medium + ",media=cdrom", "config delete=ide2,ide3", "remove " + medium} {
		if !slices.Contains(steps, want) {
			t.Errorf("the build lacks the step %q: %s", want, strings.Join(steps, "\n"))
		}
	}
	for _, s := range steps {
		if strings.Contains(s, "net0") {
			t.Errorf("a step touches a network device: %s", s)
		}
	}
}

// A Talos bake is the same: the VM has no network device at any step, and the medium holds the
// imager, the installer base and the guest agent it writes the disk from.
func TestATalosBakeHasNoNetworkDeviceAtAnyStep(t *testing.T) {
	t.Parallel()
	f, r, err := Available(DefaultNodeOS.Base())
	if err != nil {
		t.Fatal(err)
	}
	bake := Bake{NodeOS: DefaultNodeOS.Base(), Distribution: Talos, TalosVersion: "v1.14.5", Talos: testTalosPin}
	recipe, err := f.Recipe(&r, &bake, nil)
	if err != nil {
		t.Fatal(err)
	}
	recipe.mediumISO = filepath.Join(t.TempDir(), "medium.iso")
	if err = os.WriteFile(recipe.mediumISO, []byte("medium"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newBakeHost(t)
	ctx := t.Context()
	k := bakeVM(ctx, t, h, &recipe)
	if net, ok := h.vms[101]["net0"]; ok {
		t.Fatalf("the build's VM has a network device: %v", net)
	}
	if err = k.finish(ctx); err != nil {
		t.Fatal(err)
	}
	steps := h.steps()
	medium := "local:iso/" + mediumName(k.vm)
	for _, want := range []string{"config ide3=" + medium + ",media=cdrom", "config boot=order=scsi0 delete=ide2,ide3", "remove " + medium} {
		if !slices.Contains(steps, want) {
			t.Errorf("the build lacks the step %q: %s", want, strings.Join(steps, "\n"))
		}
	}
	for _, s := range steps {
		if strings.Contains(s, "net0") {
			t.Errorf("a step touches a network device: %s", s)
		}
	}
}
