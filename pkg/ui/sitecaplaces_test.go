package ui

import (
	"slices"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func TestWorkloadPlaceFollowsTheRollout(t *testing.T) {
	t.Parallel()
	base := []appliance.SitePlace{{Place: "Appliance", State: appliance.SiteInUse}}
	for name, tc := range map[string]struct {
		roll siteCARoll
		want []appliance.SitePlace
	}{
		"no cluster takes it":    {siteCARoll{}, base},
		"all run it":             {siteCARoll{Inherits: 2}, append(slices.Clone(base), appliance.SitePlace{Place: "Workload clusters", State: "In use"})},
		"one is slow":            {siteCARoll{Inherits: 2, Slow: []string{"team-a/web"}}, append(slices.Clone(base), appliance.SitePlace{Place: "Workload clusters", State: "Rolling out, slow: team-a/web"})},
		"one waits for a window": {siteCARoll{Inherits: 2, Windows: 1}, append(slices.Clone(base), appliance.SitePlace{Place: "Workload clusters", State: "Rolling out"})},
	} {
		if got := withWorkloadPlace(slices.Clone(base), tc.roll); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
