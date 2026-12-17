package provisioner

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luthermonson/go-proxmox"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const versionFresh = time.Minute

const ProxmoxVersionsAnnotation = "kubehenge.dev/proxmox-versions"

const NodeMTUsAnnotation = "kubehenge.dev/node-mtus"

type versionCache struct {
	mu   sync.Mutex
	seen map[string]versionRead
	now  func() time.Time
}

type versionRead struct {
	version string
	major   int
	at      time.Time
}

func (v *versionCache) read(ctx context.Context, c *proxmox.Client, node string) (string, int) {
	now := time.Now
	if v.now != nil {
		now = v.now
	}
	v.mu.Lock()
	have, ok := v.seen[node]
	v.mu.Unlock()
	if ok && now().Sub(have.at) < versionFresh {
		return have.version, have.major
	}
	var res struct {
		Version string `json:"version"`
	}
	if err := c.Get(ctx, "/nodes/"+url.PathEscape(node)+"/version", &res); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "reading a node's Proxmox VE version", "node", node)
		return have.version, have.major
	}
	got := versionRead{version: res.Version, major: pve.MajorOf(res.Version), at: now()}
	v.mu.Lock()
	if v.seen == nil {
		v.seen = map[string]versionRead{}
	}
	v.seen[node] = got
	v.mu.Unlock()
	return got.version, got.major
}

func (v *versionCache) keep(names []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for n := range v.seen {
		if !slices.Contains(names, n) {
			delete(v.seen, n)
		}
	}
}

func oldestMajor(online []Node) ([]Node, []Node) {
	oldest := 0
	for _, n := range online {
		if n.Major > 0 && (oldest == 0 || n.Major < oldest) {
			oldest = n.Major
		}
	}
	var kept, left []Node
	for _, n := range online {
		if oldest > 0 && n.Major > oldest {
			left = append(left, n)
		} else {
			kept = append(kept, n)
		}
	}
	return kept, left
}

func preferOldest(online []Node, hosts []string, fit func([]string) ([]string, *roomOn)) ([]string, *roomOn, bool) {
	kept, left := oldestMajor(online)
	if len(left) == 0 {
		fitted, short := fit(hosts)
		return fitted, short, false
	}
	oldest := slices.DeleteFunc(slices.Clone(hosts), func(h string) bool {
		return !slices.ContainsFunc(kept, func(n Node) bool { return n.Name == h })
	})
	if len(oldest) > 0 {
		if fitted, short := fit(oldest); short == nil {
			return fitted, nil, false
		}
	}
	fitted, short := fit(hosts)
	newer := short == nil && slices.ContainsFunc(fitted, func(h string) bool {
		return slices.ContainsFunc(left, func(n Node) bool { return n.Name == h })
	})
	return fitted, short, newer
}

func versionGroups(online []Node) map[int][]string {
	groups := map[int][]string{}
	for _, n := range online {
		if n.Major > 0 {
			groups[n.Major] = append(groups[n.Major], n.Name)
		}
	}
	for _, names := range groups {
		slices.Sort(names)
	}
	return groups
}

func mixedMajors(online []Node) bool { return len(versionGroups(online)) > 1 }

type VersionGroup struct {
	Major int
	Nodes []string
}

func versionNote(online []Node) string {
	groups := versionGroups(online)
	if len(groups) <= 1 {
		return ""
	}
	var parts []string
	for _, major := range slices.Sorted(mapKeys(groups)) {
		parts = append(parts, fmt.Sprintf("%d=%s", major, strings.Join(groups[major], ",")))
	}
	return strings.Join(parts, ";")
}

func mapKeys[K comparable, V any](m map[K]V) func(yield func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func ParseVersionNote(note string) []VersionGroup {
	var groups []VersionGroup
	for part := range strings.SplitSeq(note, ";") {
		major, nodes, ok := strings.Cut(part, "=")
		n, err := strconv.Atoi(major)
		if !ok || err != nil || nodes == "" {
			continue
		}
		groups = append(groups, VersionGroup{Major: n, Nodes: strings.Split(nodes, ",")})
	}
	slices.SortFunc(groups, func(a, b VersionGroup) int { return a.Major - b.Major })
	return groups
}

func mixedPVE(ctx context.Context, c *proxmox.Client, cache *versionCache) (bool, error) {
	var nodes []pveNode
	if err := c.Get(ctx, "/nodes", &nodes); err != nil {
		return false, fmt.Errorf("listing nodes: %w", err)
	}
	var online []Node
	var names []string
	for _, n := range nodes {
		if n.Status != nodeOnline {
			continue
		}
		_, major := cache.read(ctx, c, n.Node)
		online = append(online, Node{Name: n.Node, Major: major})
		names = append(names, n.Node)
	}
	cache.keep(names)
	return mixedMajors(online), nil
}
