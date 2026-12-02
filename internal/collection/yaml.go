package collection

import (
	"log/slog"
	"strconv"

	"github.com/gonzalop/hago/internal/pyval"
)

// NewYAML returns an empty YamlCollection: items from configuration.yaml,
// loaded with LoadYAML or LoadIDLess, sharing ids with the collections of
// ids.
func NewYAML(ids *IDManager) *Collection { return New(nil, Hooks{}, ids) }

// LoadYAML is YamlCollection.async_load: data replaces the items; an id
// another item already has is skipped.
//
// shortcut: the items gone are removed in their load order; HA removes
// them in the order of a set of their ids.
func (c *Collection) LoadYAML(log *slog.Logger, data []*pyval.Dict) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	old := make(map[string]bool, len(c.items))
	for id := range c.items {
		old[id] = true
	}
	c.mu.Unlock()
	var changes []Change
	for _, item := range data {
		idv, _ := item.GetStr("id")
		id := pyval.Str(idv)
		if old[id] {
			delete(old, id)
			c.mu.Lock()
			c.items[id] = item
			c.mu.Unlock()
			changes = append(changes, Change{Updated, id, item})
			continue
		}
		c.ids.mu.Lock()
		if c.ids.has(id) {
			c.ids.mu.Unlock()
			log.Warn("Duplicate ID '" + id + "' detected, skipping")
			continue
		}
		c.mu.Lock()
		c.order = append(c.order, id)
		c.items[id] = item
		c.mu.Unlock()
		c.ids.mu.Unlock()
		changes = append(changes, Change{Added, id, item})
	}
	c.mu.Lock()
	keep := c.order[:0]
	var removed []Change
	for _, id := range c.order {
		if old[id] {
			removed = append(removed, Change{Removed, id, c.items[id]})
			delete(c.items, id)
		} else {
			keep = append(keep, id)
		}
	}
	c.order = keep
	c.mu.Unlock()
	c.notify(append(changes, removed...))
}

// LoadIDLess is IDLessCollection.async_load: every item is removed, then
// data is added under new fake ids.
func (c *Collection) LoadIDLess(data []*pyval.Dict) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	removed := make([]Change, 0, len(c.order))
	for _, id := range c.order {
		removed = append(removed, Change{Removed, id, c.items[id]})
	}
	c.order, c.items = nil, map[string]*pyval.Dict{}
	c.mu.Unlock()
	c.notify(removed)
	added := make([]Change, 0, len(data))
	c.mu.Lock()
	for _, item := range data {
		c.counter++
		id := "fakeid-" + strconv.Itoa(c.counter)
		c.order = append(c.order, id)
		c.items[id] = item
		added = append(added, Change{Added, id, item})
	}
	c.mu.Unlock()
	c.notify(added)
}
