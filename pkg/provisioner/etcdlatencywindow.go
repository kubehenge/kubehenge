package provisioner

import (
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

const etcdBaselineKeep = time.Hour

type fsyncWindows struct {
	mu       sync.Mutex
	clusters map[types.UID]*fsyncBaselines
}

type fsyncBaselines struct {
	read    time.Time
	members map[string][]fsyncBucket
}

func (w *fsyncWindows) observe(uid types.UID, member string, current []fsyncBucket) MemberFsync {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.clusters == nil {
		w.clusters = map[types.UID]*fsyncBaselines{}
	}
	c := w.clusters[uid]
	if c == nil {
		c = &fsyncBaselines{members: map[string][]fsyncBucket{}}
		w.clusters[uid] = c
	}
	window, ok := windowOf(c.members[member], current)
	if !ok {
		c.members[member] = current
		return MemberFsync{Member: member}
	}
	p99, syncs := quantileOf(window)
	if syncs < etcdFsyncSamples {
		return MemberFsync{Member: member, Syncs: syncs}
	}
	c.members[member] = current
	return MemberFsync{Member: member, P99: p99, Syncs: syncs}
}

func windowOf(base, current []fsyncBucket) ([]fsyncBucket, bool) {
	if len(base) != len(current) {
		return nil, false
	}
	window := make([]fsyncBucket, len(current))
	for i := range current {
		if current[i].le != base[i].le || current[i].count < base[i].count {
			return nil, false
		}
		window[i] = fsyncBucket{le: current[i].le, count: current[i].count - base[i].count}
	}
	return window, true
}

func (w *fsyncWindows) retain(uid types.UID, now time.Time, members []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if c := w.clusters[uid]; c != nil {
		c.read = now
		for name := range c.members {
			if !slices.Contains(members, name) {
				delete(c.members, name)
			}
		}
	}
	for id, c := range w.clusters {
		if id != uid && now.Sub(c.read) > etcdBaselineKeep {
			delete(w.clusters, id)
		}
	}
}
