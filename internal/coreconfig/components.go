package coreconfig

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/metadata"
)

// ComponentSet is HA's _ComponentSet: loaded components ("light") and
// platforms ("hue.light"), with the derived top-level and all-components
// sets.
type ComponentSet struct {
	mu       sync.RWMutex
	set      map[string]bool
	topLevel map[string]bool
	all      map[string]bool
}

func (c *ComponentSet) init() {
	c.set, c.topLevel, c.all = map[string]bool{}, map[string]bool{}, map[string]bool{}
}

// Add records a loaded component or "<integration>.<domain>" platform.
func (c *ComponentSet) Add(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if integration, domain, ok := strings.Cut(name, "."); ok {
		if slices.Contains(metadata.EntityPlatforms, domain) {
			c.all[integration] = true
		}
	} else {
		c.topLevel[name] = true
		c.all[name] = true
	}
	c.set[name] = true
}

// Remove forgets a top-level component; platforms cannot be removed.
func (c *ComponentSet) Remove(name string) error {
	if strings.Contains(name, ".") {
		return fmt.Errorf("_ComponentSet does not support removing sub-components")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.topLevel[name] {
		return fmt.Errorf("KeyError: %q", name)
	}
	delete(c.topLevel, name)
	delete(c.set, name)
	return nil
}

// Has reports whether name (component or platform) is loaded.
func (c *ComponentSet) Has(name string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.set[name]
}

// List returns the loaded components and platforms, sorted.
func (c *ComponentSet) List() []string { return c.sorted(c.set) }

// TopLevel returns the loaded top-level components, sorted.
func (c *ComponentSet) TopLevel() []string { return c.sorted(c.topLevel) }

// All returns every loaded integration, including those that only provide
// platforms, sorted.
func (c *ComponentSet) All() []string { return c.sorted(c.all) }

func (c *ComponentSet) sorted(m map[string]bool) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
