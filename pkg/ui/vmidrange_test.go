package ui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestVMIDRangeSuggestionSkipsBlocksGuestsHold(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		vmids []int
		next  pve.NextID
		want  string
	}{
		"nothing held":            {want: `"range":"100000-100999"`},
		"a guest in the first":    {vmids: []int{100, 100500}, want: `"range":"101000-101999"`},
		"inside the next-id pool": {next: pve.NextID{Lower: 100000, Upper: 101000}, want: `"range":"101000-101999"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, b := preflightHarness(t)
			h.accounts.vmids = c.vmids
			h.accounts.nextID = c.next
			rec := b.do("GET", "/api/setup/vm-id-range", "")
			expect(t, rec, http.StatusOK)
			if !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("answered %s, want %s", rec.Body.String(), c.want)
			}
		})
	}
}
