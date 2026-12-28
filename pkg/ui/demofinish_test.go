package ui

import (
	"testing"
	"time"
)

func TestARunFinishesThoughTheDemosClockIsStopped(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		passed, real time.Duration
		ran          bool
	}{
		"just asked":    {0, 0, false},
		"clock moved":   {demoRunTakes, 0, true},
		"clock stopped": {0, demoRunTakes, true},
	} {
		asked := demoAsked{demoAt, time.Now().Add(-c.real)}
		if asked.ran(demoAt.Add(c.passed)) != c.ran {
			t.Errorf("%s: ran is not %v", name, c.ran)
		}
	}
}
