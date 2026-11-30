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
