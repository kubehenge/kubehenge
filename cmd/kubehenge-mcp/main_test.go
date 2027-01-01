package main

import (
	"os/exec"
	"strings"
	"testing"
)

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
