package installer

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// The end screen of an install that ended with warnings still fits 80 by 24, with the address and
// how to sign in on it.
func TestEndScreenFitsEightyByTwentyFour(t *testing.T) {
	t.Parallel()
	s := prepared(t, newHarness(t, opts{}), Config{})
	warnings := []string{
		"container 100 could not install unattended-upgrades from Debian's mirrors (exit status 100). Update it with: pct exec 100 -- sh -c 'apt-get update && apt-get -y upgrade'",
		"container 100 has no IPv6 address, so its certificate names IPv4 only. Fix IPv6, then run: sh install.sh --certificate",
		"the appliance is installed, but adding the entry to this node's Proxmox VE interface failed (exit status 1). See /var/log/kubehenge/install.log",
	}
	for n := 0; n <= len(warnings); n++ {
		m := NewModel(s, nil)
		m.width, m.height, m.stage = 80, 24, stEnd
		m.res = &Result{
			CTID: "100", URL: "https://kubehenge.example.org/", Address: "192.0.2.40", Name: "kubehenge.example.org", AddressURL: "https://192.0.2.40/",
			Fingerprint: strings.Repeat("AB:", 31) + "AB", ValidUntil: time.Now(), MadeHere: true, Version: "0.14.0",
			Warnings: warnings[:n], LogPath: "/var/log/kubehenge/install-20261202-101500.log",
		}
		out := ansi.Strip(m.render())
		if lines := strings.Count(strings.TrimRight(out, "\n"), "\n") + 1; lines > m.height {
			t.Errorf("%d warnings: %d lines on a screen of %d", n, lines, m.height)
		}
		for _, want := range []string{"Open", "https://kubehenge.example.org/", "Sign in", "any key closes"} {
			if !strings.Contains(out, want) {
				t.Errorf("%d warnings: no %q", n, want)
			}
		}
	}
}
