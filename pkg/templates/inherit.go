package templates

import (
	"context"
	"slices"

	"github.com/luthermonson/go-proxmox"
)

// newestBuilds are the builds in the pool, newest first.
func (b *Builder) newestBuilds(ctx context.Context) ([]*proxmox.ClusterResource, error) {
	list, err := b.List(ctx)
	if err != nil {
		return nil, err
	}
	type dated struct {
		r  *proxmox.ClusterResource
		at int64
	}
	var builds []dated
	for _, r := range list {
		if at, built := BuildOf(ParseTags(r.Tags)); built {
			builds = append(builds, dated{r, at.UnixNano()})
		}
	}
	slices.SortFunc(builds, func(x, y dated) int { return int(y.at - x.at) })
	out := make([]*proxmox.ClusterResource, len(builds))
	for i, d := range builds {
		out[i] = d.r
	}
	return out, nil
}
