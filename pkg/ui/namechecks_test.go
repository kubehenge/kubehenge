package ui

import (
	"strings"
	"testing"
)

func TestAddressHostTakesNamesAsTheInstallerDoes(t *testing.T) {
	t.Parallel()
	for name, ok := range map[string]bool{"kubehenge.example.org": true, "https://Kubehenge.example.org/": true, "192.0.2.10": true, "-": false, "a_b.example.org": false, "a..b": false, "": false} {
		if _, got := addressHost(name); got != ok {
			t.Errorf("addressHost(%q) ok = %v, want %v", name, got, ok)
		}
	}
}

func TestATokenCommentCountsCharacters(t *testing.T) {
	t.Parallel()
	if p := (&newAPIToken{Name: "ci", Comment: strings.Repeat("ü", maxTokenNote)}).problem(); p != "" {
		t.Errorf("255 characters: %s", p)
	}
	if p := (&newAPIToken{Name: "ci", Comment: strings.Repeat("ü", maxTokenNote+1)}).problem(); p == "" {
		t.Error("256 characters are taken")
	}
}
