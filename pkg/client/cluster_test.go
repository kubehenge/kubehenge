package client

import (
	"strings"
	"testing"
)

func readyCluster() *Cluster {
	three := Replicas{Desired: 3, Ready: 3, Available: 3, UpToDate: 3}
	return &Cluster{Available: true, ControlPlane: three, Workers: three}
}

func TestSettled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		change  func(*Cluster)
		settled bool
		stops   string
	}{
		{name: "ready", change: func(*Cluster) {}, settled: true},
		{name: "changing", change: func(c *Cluster) { c.Changing = true }},
		{name: "fewer workers than asked", change: func(c *Cluster) { c.Workers = Replicas{Desired: 2, Ready: 2, Available: 2, UpToDate: 2} }},
		{name: "more workers than asked", change: func(c *Cluster) { c.Workers = Replicas{Desired: 4, Ready: 4, Available: 4, UpToDate: 4} }},
		{name: "paused", change: func(c *Cluster) { c.Paused = true }, stops: "paused"},
		{name: "failed", change: func(c *Cluster) { c.Phase = "Failed" }, stops: "failed"},
	} {
		c := readyCluster()
		tc.change(c)
		settled, err := c.Settled(3, 3)
		said := ""
		if err != nil {
			said = err.Error()
		}
		if settled != tc.settled || (err != nil) != (tc.stops != "") || !strings.Contains(said, tc.stops) {
			t.Errorf("%s: settled %v, %v", tc.name, settled, err)
		}
	}
}
