package provisioner

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

func TestSupersededKubeadmPatchesGoWhenNothingNeedsThem(t *testing.T) {
	t.Parallel()
	line := func(version string) []string {
		l, err := MachineLine("kubeadm", version, templates.DefaultNodeOS)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	next := uint64(0)
	built := func(l []string, at time.Time) templates.Built {
		next++
		tags := templates.LineKey(l) + ";" + templates.BuildTag(at)
		return templates.Built{Resource: &proxmox.ClusterResource{VMID: next, Tags: tags}, At: at}
	}
	old, newest, other := line("v1.36.3"), line("v1.36.5"), line("v1.35.9")
	pool := func() map[string][]templates.Built {
		next = 0
		return map[string][]templates.Built{
			templates.LineKey(old):    {built(old, day(8))},
			templates.LineKey(newest): {built(newest, day(15))},
			templates.LineKey(other):  {built(other, day(1))},
		}
	}
	// The superseded patch is VM 1 of the pool.
	deleted := func(builds map[string][]templates.Built, clusters []refreshedCluster, pending map[string]bool) []uint64 {
		gone := unneededBuilds(builds, nil, clusters, pending, 2, DefaultNodeImageSoak)
		out := make([]uint64, 0, len(gone))
		for _, b := range gone {
			out = append(out, b.Resource.VMID)
		}
		return out
	}

	if got := deleted(pool(), nil, nil); !slices.Equal(got, []uint64{1}) {
		t.Errorf("deleted %v, want only the superseded patch: the newest of each minor stays", got)
	}
	running := []refreshedCluster{{name: "web", lines: [][]string{old}, t: day(20)}}
	if got := deleted(pool(), running, nil); len(got) != 0 {
		t.Errorf("deleted %v, but a cluster runs the superseded patch", got)
	}
	builds := pool()
	pending := map[string]bool{strings.Join(templates.ParseTags(builds[templates.LineKey(old)][0].Resource.Tags), ";"): true}
	if got := deleted(builds, nil, pending); len(got) != 0 {
		t.Errorf("deleted %v, but a pending machine selects the superseded patch", got)
	}
}
