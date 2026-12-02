package camera

// This file is HA's components/camera/prefs.py.

import (
	"errors"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

const (
	prefPreloadStream = "preload_stream"
	prefOrientation   = "orientation"
	// orientationNoTransform is Orientation.NO_TRANSFORM.
	orientationNoTransform = int64(1)
)

// streamSettings is DynamicStreamSettings.
type streamSettings struct {
	preloadStream bool
	orientation   int64
}

func (s streamSettings) asDict() *pyval.Dict {
	return pyval.DictOf(prefPreloadStream, s.preloadStream, prefOrientation, s.orientation)
}

// prefs is CameraPreferences: preload_stream in .storage/camera,
// orientation in the entity registry options.
type prefs struct {
	m     *entity.Manager
	store *storage.Store

	mu      sync.Mutex
	preload *pyval.Dict // entity_id -> {"preload_stream": bool}
	cache   map[string]*streamSettings
}

func loadPrefs(m *entity.Manager) (*prefs, error) {
	p := &prefs{m: m, store: storage.New(m.Hass(), 1, 1, Domain, storage.Options{}),
		cache: map[string]*streamSettings{}}
	v, err := p.store.Load()
	if err != nil {
		return nil, err
	}
	p.preload, _ = v.(*pyval.Dict)
	if p.preload == nil {
		p.preload = pyval.NewDict()
	}
	_, _ = m.Hass().Bus.Listen(registry.EventEntityRegistryUpdated, p.registryUpdated, func(d *pyval.Dict) bool {
		action, _ := d.GetStr("action")
		_, renamed := d.GetStr("old_entity_id")
		id, _ := d.GetStr("entity_id")
		domain, _, _ := strings.Cut(pyval.Str(id), ".")
		return (action == "remove" || action == "update" && renamed) && domain == Domain
	})
	return p, nil
}

func (p *prefs) save() { p.store.DelaySave(func() any { return p.snapshot() }, 0) }

func (p *prefs) snapshot() any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.preload.Copy()
}

// registryUpdated drops or moves the preferences of a removed or renamed
// camera.
func (p *prefs) registryUpdated(ev *core.Event) {
	if p.moved(ev) {
		p.save()
	}
}

// moved updates the preferences for a registry event and reports whether
// the store changed.
func (p *prefs) moved(ev *core.Event) bool {
	action, _ := ev.Data.GetStr("action")
	idv, _ := ev.Data.GetStr("entity_id")
	id := pyval.Str(idv)
	p.mu.Lock()
	defer p.mu.Unlock()
	if action == "remove" {
		delete(p.cache, id)
		_, ok := p.preload.GetStr(id)
		p.preload.Delete(id)
		return ok
	}
	oldv, _ := ev.Data.GetStr("old_entity_id")
	old := pyval.Str(oldv)
	// The same settings object: a running stream holds it.
	if s, ok := p.cache[old]; ok {
		delete(p.cache, old)
		p.cache[id] = s
	} else {
		delete(p.cache, id)
	}
	oldPrefs, hadOld := p.preload.GetStr(old)
	_, hadNew := p.preload.GetStr(id)
	p.preload.Delete(old)
	p.preload.Delete(id)
	if hadOld {
		_ = p.preload.Set(id, oldPrefs)
	}
	return hadOld || hadNew
}

// settings is get_dynamic_stream_settings.
func (p *prefs) settings(entityID string) streamSettings {
	p.mu.Lock()
	defer p.mu.Unlock()
	return *p.settingsLocked(entityID)
}

func (p *prefs) settingsLocked(entityID string) *streamSettings {
	if s, ok := p.cache[entityID]; ok {
		return s
	}
	s := &streamSettings{orientation: orientationNoTransform}
	if v, ok := p.preload.GetStr(entityID); ok {
		if d, ok := v.(*pyval.Dict); ok {
			b, _ := d.GetStr(prefPreloadStream)
			s.preloadStream, _ = b.(bool)
		}
	}
	if e := p.m.Registries().Entities.Get(entityID); e != nil && e.Options != nil {
		if o, ok := e.Options.GetStr(Domain); ok {
			if d, ok := o.(*pyval.Dict); ok {
				if n, ok := d.GetStr(prefOrientation); ok {
					s.orientation, _ = n.(int64)
				}
			}
		}
	}
	p.cache[entityID] = s
	return s
}

var errOrientation = errors.New("Orientation is only supported on entities set up through config flows")

// update is async_update.
func (p *prefs) update(entityID string, preload *bool, orientation *int64) (streamSettings, error) {
	p.mu.Lock()
	if preload != nil {
		if s, ok := p.cache[entityID]; ok {
			s.preloadStream = *preload
		}
		_ = p.preload.Set(entityID, pyval.DictOf(prefPreloadStream, *preload))
		data := p.preload.Copy()
		p.mu.Unlock()
		if err := p.store.Save(data); err != nil {
			return streamSettings{}, err
		}
	} else {
		p.mu.Unlock()
	}
	if orientation != nil {
		reg := p.m.Registries().Entities
		if reg.Get(entityID) == nil {
			return streamSettings{}, errOrientation
		}
		if _, err := reg.UpdateEntityOptions(entityID, Domain, pyval.DictOf(prefOrientation, *orientation)); err != nil {
			return streamSettings{}, err
		}
		p.mu.Lock()
		if s, ok := p.cache[entityID]; ok {
			s.orientation = *orientation
		}
		p.mu.Unlock()
	}
	return p.settings(entityID), nil
}
