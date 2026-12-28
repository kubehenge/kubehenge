package mcp

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

func TestInstructionsFit(t *testing.T) {
	t.Parallel()
	if n := utf8.RuneCountInString(Instructions); n >= 4096 {
		t.Errorf("%d characters", n)
	}
	// A client may keep only the start, so the first part ends within it.
	if end := strings.Index(Instructions, "\n## "); end < 0 || end > 512 {
		t.Errorf("the first part ends at %d", end)
	}
}

func TestInstructionsNameRealTools(t *testing.T) {
	t.Parallel()
	for _, m := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(Instructions, -1) {
		if m[1] != "cluster_output" && m[1] != "ask" && !slices.ContainsFunc(assist.Actions, func(a assist.Action) bool { return a.Name == m[1] }) {
			t.Errorf("no tool %s", m[1])
		}
	}
}
