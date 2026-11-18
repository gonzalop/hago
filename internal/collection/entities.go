package collection

import (
	"context"
	"sync"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// Entity is a CollectionEntity: an entity backed by a collection item.
type Entity interface {
	entity.Entity
	// UpdateConfig applies a changed item (async_update_config).
	UpdateConfig(item *pyval.Dict)
}

// SyncEntities keeps a component's entities in step with the collection
// (sync_entity_lifecycle): an entity per item, its unique id the item id,
// registered under the component's own platform.
func SyncEntities(c *Collection, m *entity.Manager, comp *entity.Component, create func(item *pyval.Dict) Entity) {
	var mu sync.Mutex
	entities := map[string]Entity{}
	reg := m.Registries().Entities
	get := func(id string) Entity {
		if eid := reg.GetEntityID(comp.Domain(), comp.Domain(), id); eid != "" {
			e, _ := comp.Entity(eid).(Entity)
			return e
		}
		mu.Lock()
		defer mu.Unlock()
		return entities[id]
	}
	c.ListenSet(func(changes []Change) {
		ctx := context.Background()
		var added []entity.Entity
		for _, ch := range changes {
			switch ch.Type {
			case Added:
				e := create(ch.Item)
				mu.Lock()
				entities[ch.ID] = e
				mu.Unlock()
				added = append(added, e)
			case Removed:
				if eid := reg.GetEntityID(comp.Domain(), comp.Domain(), ch.ID); eid != "" {
					reg.Remove(eid)
				} else if e := get(ch.ID); e != nil {
					entity.Remove(ctx, e, true)
				}
				mu.Lock()
				delete(entities, ch.ID)
				mu.Unlock()
			case Updated:
				if e := get(ch.ID); e != nil {
					e.UpdateConfig(ch.Item)
				}
			}
		}
		if len(added) > 0 {
			if err := comp.AddEntities(ctx, added, false); err != nil {
				m.Hass().Log.Error("Error adding collection entities", "domain", comp.Domain(), "err", err)
			}
		}
	})
}
