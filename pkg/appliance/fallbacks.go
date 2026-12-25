package appliance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// fallbacksFile holds the other Proxmox VE nodes' API addresses, by node name, so that the appliance
// fails over at once when it starts during an outage of the node it is set up with. It is absent
// where there is no other node.
const fallbacksFile = "proxmox-fallbacks.json"

// savedFallbacks reads the file, and says whether it could: a file that does not parse reads as
// empty.
func (a *Appliance) savedFallbacks() (map[string]string, bool) {
	raw, err := os.ReadFile(filepath.Join(a.Dir, fallbacksFile))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, true
	}
	var saved map[string]string
	if err != nil || json.Unmarshal(raw, &saved) != nil {
		return map[string]string{}, false
	}
	return saved, true
}

// FallbackURLs are the saved fallbacks' URLs, sorted by node name.
func (a *Appliance) FallbackURLs() []string {
	saved, _ := a.savedFallbacks()
	return urlsByNode(saved)
}

func urlsByNode(byNode map[string]string) []string {
	urls := make([]string, 0, len(byNode))
	for _, name := range slices.Sorted(maps.Keys(byNode)) {
		urls = append(urls, byNode[name])
	}
	return urls
}

// Endpoints are the Proxmox VE API's URL and its fallbacks'.
func (a *Appliance) Endpoints() []string {
	return append([]string{a.ProxmoxURL}, a.FallbackURLs()...)
}

// UseFallbacks has this process's Proxmox VE clients use the saved fallbacks. It does nothing
// where there are none, which leaves any the command line gave.
func (a *Appliance) UseFallbacks() error {
	urls := a.FallbackURLs()
	if len(urls) == 0 {
		return nil
	}
	if err := pve.SetFallbacks(a.ProxmoxURL, urls); err != nil {
		return fmt.Errorf("the saved fallbacks: %w", err)
	}
	return nil
}

// refreshFallbacks reads the Proxmox VE cluster's other nodes with the ticket and saves the URL each
// one's API is reached at, from here with the CA in use. A node that gave no connection keeps the
// entry it had, a node that is no longer a member loses its entry, and where Proxmox VE refuses the
// list every entry stays. It never fails the run: a fallback is best effort.
func (a *Appliance) refreshFallbacks(ctx context.Context, t *pve.Ticket) {
	saved, parsed := a.savedFallbacks()
	cfg := pve.Config{URL: a.ProxmoxURL, CAFile: a.ProxmoxCAFile, Insecure: a.ProxmoxInsecure}
	next, err := a.mergeFallbacks(ctx, cfg, t, saved)
	if err != nil {
		a.Log.Warn("reading the Proxmox VE cluster's nodes failed, so the saved fallbacks stay", "error", err)
		next = saved
	}
	// The node that answers is not among the others, and it may be the only way in.
	for name, u := range saved {
		if strings.EqualFold(u, pve.Fallback(a.ProxmoxURL)) {
			next[name] = u
		}
	}
	if err == nil && (!parsed || !maps.Equal(next, saved)) {
		if err = a.saveFallbacks(next); err != nil {
			a.Log.Warn("saving the Proxmox VE fallbacks failed", "error", err)
		}
	}
	if err = pve.SetFallbacks(a.ProxmoxURL, urlsByNode(next)); err != nil {
		a.Log.Warn("the saved Proxmox VE fallbacks are not usable", "error", err)
	}
}

func (a *Appliance) saveFallbacks(byNode map[string]string) error {
	path := filepath.Join(a.Dir, fallbacksFile)
	if len(byNode) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removing %s: %w", path, err)
		}
		return nil
	}
	raw, err := json.MarshalIndent(byNode, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the fallbacks: %w", err)
	}
	return WriteFileAtomic(path, raw)
}

func (a *Appliance) mergeFallbacks(ctx context.Context, cfg pve.Config, t *pve.Ticket, saved map[string]string) (map[string]string, error) {
	c, err := pve.ConnectSession(cfg, t)
	if err != nil {
		return nil, fmt.Errorf("connecting to Proxmox VE: %w", err)
	}
	nodes, err := pve.OtherNodes(ctx, c.Get)
	if err != nil {
		return nil, fmt.Errorf("listing the nodes: %w", err)
	}
	type verdict struct {
		url      string
		answered bool
	}
	verdicts := make(map[string]verdict, len(nodes))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, address := range nodes {
		wg.Go(func() {
			u, answered := pve.FallbackFor(ctx, cfg, address)
			mu.Lock()
			verdicts[name] = verdict{u, answered}
			mu.Unlock()
		})
	}
	wg.Wait()
	next := map[string]string{}
	for name, v := range verdicts {
		switch {
		case !v.answered:
			if old, ok := saved[name]; ok {
				next[name] = old
			}
		case v.url != "" && !strings.EqualFold(v.url, strings.TrimSuffix(a.ProxmoxURL, "/")):
			next[name] = v.url
		}
	}
	return next, nil
}
