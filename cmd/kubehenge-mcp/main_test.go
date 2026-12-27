package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The bundle holds one program per system, so a heavy import makes it too large to download.
func TestTheBundlesProgramStaysSmall(t *testing.T) {
	t.Parallel()
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for dep := range strings.Lines(string(out)) {
		if strings.HasPrefix(dep, "k8s.io/") || strings.HasPrefix(dep, "sigs.k8s.io/controller-runtime") {
			t.Fatalf("it imports %s", dep)
		}
	}
}
