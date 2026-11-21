package entity

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/registry"
)

// Component is an EntityComponent: the platforms and entities of one
// entity domain (e.g. light).
type Component struct {
	m            *Manager
	domain       string
	scanInterval time.Duration

	mu        sync.Mutex
	platforms map[string]*Platform
	own       *Platform
	unsubStop func()
}

// NewComponent creates the component of a domain and registers it
// (hass.data[DATA_INSTANCES]). It stops polling when HA stops.
func (m *Manager) NewComponent(domain string, scanInterval time.Duration) *Component {
	if scanInterval == 0 {
		scanInterval = DefaultScanInterval
	}
	c := &Component{m: m, domain: domain, scanInterval: scanInterval, platforms: map[string]*Platform{}}
	c.own = c.initPlatform(domain, domain, PlatformOptions{})
	m.mu.Lock()
	m.components[domain] = c
	hooks := m.onComponent[domain]
	m.mu.Unlock()
	c.unsubStop = m.hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { c.shutdown() })
	for _, fn := range hooks {
		fn(c)
	}
	return c
}

// OnComponent runs fn when the domain's component is created, for the
// parts of a component's setup that live outside the entity model (its
// views and websocket commands).
// fn runs at once when the component already exists.
func (m *Manager) OnComponent(domain string, fn func(*Component)) {
	m.mu.Lock()
	if m.onComponent == nil {
		m.onComponent = map[string][]func(*Component){}
	}
	m.onComponent[domain] = append(m.onComponent[domain], fn)
	c := m.components[domain]
	m.mu.Unlock()
	if c != nil {
		fn(c)
	}
}

// Domain is the entity domain.
func (c *Component) Domain() string { return c.domain }

func (c *Component) initPlatform(key, platformName string, o PlatformOptions) *Platform {
	if o.ScanInterval == 0 {
		o.ScanInterval = c.scanInterval
	}
	p := c.m.NewPlatform(c.domain, platformName, o)
	c.mu.Lock()
	c.platforms[key] = p
	c.mu.Unlock()
	return p
}

// AddEntities adds entities to the component's own platform
// (EntityComponent.async_add_entities).
func (c *Component) AddEntities(ctx context.Context, entities []Entity, updateBeforeAdd bool) error {
	return c.own.AddEntities(ctx, entities, updateBeforeAdd, nil)
}

// Entities returns all entities of the domain, in the order they were
// added.
func (c *Component) Entities() []Entity {
	c.m.mu.Lock()
	idx := c.m.domainEntities[c.domain]
	out := make([]Entity, 0, len(idx))
	for _, e := range idx {
		out = append(out, e)
	}
	c.m.mu.Unlock()
	sortByAdd(out)
	return out
}

// Entity returns an entity of the domain (get_entity).
func (c *Component) Entity(entityID string) Entity {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	return c.m.domainEntities[c.domain][entityID]
}

// YAMLPlatform returns the platform for a YAML platform entry, creating it
// on first use (async_setup_platform's keying by type, scan interval and
// entity namespace). A zero scanInterval uses the component's.
func (c *Component) YAMLPlatform(platformName string, scanInterval time.Duration, namespace *string, parallelUpdates *int) *Platform {
	ns := ""
	if namespace != nil {
		ns = "\x00" + *namespace
	}
	key := fmt.Sprintf("%s\x00%d%s", platformName, scanInterval, ns)
	c.mu.Lock()
	p, ok := c.platforms[key]
	c.mu.Unlock()
	if ok {
		return p
	}
	return c.initPlatform(key, platformName, PlatformOptions{ScanInterval: scanInterval, EntityNamespace: namespace, ParallelUpdates: parallelUpdates})
}

// EntryPlatform creates the platform of a config entry (async_setup_entry).
func (c *Component) EntryPlatform(entry *registry.ConfigEntry, scanInterval time.Duration, parallelUpdates *int) (*Platform, error) {
	c.mu.Lock()
	_, dup := c.platforms[entry.EntryID]
	c.mu.Unlock()
	if dup {
		return nil, fmt.Errorf("Config entry %s (%s) for %s.%s has already been setup!", entry.Title, entry.EntryID, entry.Domain, c.domain)
	}
	return c.initPlatform(entry.EntryID, entry.Domain, PlatformOptions{ScanInterval: scanInterval, ConfigEntry: entry, ParallelUpdates: parallelUpdates}), nil
}

// UnloadEntry destroys a config entry's platform (async_unload_entry).
func (c *Component) UnloadEntry(ctx context.Context, entry *registry.ConfigEntry) {
	c.mu.Lock()
	p, ok := c.platforms[entry.EntryID]
	delete(c.platforms, entry.EntryID)
	c.mu.Unlock()
	if !ok {
		c.m.log.Warn(fmt.Sprintf("Ignored unload request for config entry %s (%s) in %s.%s; no platform is loaded, it was never set up or has already been unloaded", entry.Title, entry.EntryID, entry.Domain, c.domain))
		return
	}
	p.Destroy(ctx)
}

// RemoveEntity removes an entity from whichever platform has it.
func (c *Component) RemoveEntity(ctx context.Context, entityID string) {
	c.mu.Lock()
	var found *Platform
	for _, p := range c.platforms {
		if p.Entity(entityID) != nil {
			found = p
			break
		}
	}
	c.mu.Unlock()
	if found != nil {
		found.RemoveEntity(ctx, entityID)
	}
}

// Reset removes every entity: the own platform is reset and the others
// destroyed (_async_reset).
func (c *Component) Reset(ctx context.Context) {
	c.mu.Lock()
	var destroy []*Platform
	for key, p := range c.platforms {
		if key == c.domain {
			continue
		}
		destroy = append(destroy, p)
		delete(c.platforms, key)
	}
	c.mu.Unlock()
	c.own.Reset(ctx)
	for _, p := range destroy {
		p.Destroy(ctx)
	}
}

func (c *Component) shutdown() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.platforms {
		p.StopPolling()
	}
}
