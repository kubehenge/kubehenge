package templates

import "sync"

type SiteCache struct {
	mu      sync.Mutex
	entries map[int]cachedSite
}

type cachedSite struct {
	name     string
	site     Site
	facts    *BuildFacts
	hardware *Hardware
}

func (c *SiteCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *SiteCache) get(id int) (cachedSite, bool) {
	if c == nil {
		return cachedSite{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	return e, ok
}

func (c *SiteCache) put(id int, e cachedSite) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[int]cachedSite{}
	}
	c.entries[id] = e
}

func (c *SiteCache) keepOnly(listed map[int]bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.entries {
		if !listed[id] {
			delete(c.entries, id)
		}
	}
}
