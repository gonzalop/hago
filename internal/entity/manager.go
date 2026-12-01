package entity

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// Source is an entity_sources entry.
type Source struct {
	Domain      string // the platform (integration) name
	ConfigEntry string // "" when the entity has no config entry

	added uint64 // insertion order of the entity_sources dict
}

// Translator returns flattened translations ("component.<integration>.
// <category>.…") for one language, category and integration.
type Translator func(language, category, integration string) map[string]string

// Options configure a Manager.
type Options struct {
	Log *slog.Logger
	// Language is hass.config.language ("en" when empty).
	Language string
	// Translator defaults to the English strings embedded by hagen.
	Translator Translator
	// Customize returns the YAML customize overrides for an entity id.
	Customize func(entityID string) *pyval.Dict
	// GroupMembers returns the members of a group entity (new-style group
	// helpers); old-style group.* states are expanded without it.
	GroupMembers func(entityID string) ([]string, bool)
	// IsAllowedPath is hass.config.is_allowed_path.
	IsAllowedPath func(path string) bool
}

// Manager holds the entity model state of one instance: the hass.data
// entries entity.py and entity_platform.py keep (entity sources, entities
// by domain and by domain+platform, platforms by name, components).
type Manager struct {
	hass *core.Hass
	reg  *registry.Registries
	log  *slog.Logger
	opts Options

	mu              sync.Mutex
	sources         map[string]Source
	sourceSeq       uint64
	domainEntities  map[string]map[string]Entity
	domainPlatforms map[[2]string]map[string]Entity
	platforms       map[string][]*Platform
	components      map[string]*Component
	regTrack        map[string][]*Base
	devTrack        map[string][]*Base
	trCache         map[[3]string]map[string]string
	seq             uint64
	restore         *restoreData
	users           UserLookup
	templates       Templates
	onComponent     map[string][]func(*Component)
}

// NewManager creates the entity model for h. It listens for registry
// updates and, as HA's entity registry does, keeps "restored" unavailable
// states in sync with registry entries and writes them at start.
func NewManager(h *core.Hass, reg *registry.Registries, o Options) *Manager {
	if o.Log == nil {
		o.Log = h.Log
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Language == "" {
		o.Language = "en"
	}
	if o.Translator == nil {
		o.Translator = EmbeddedTranslations
	}
	m := &Manager{
		hass: h, reg: reg, log: o.Log, opts: o,
		sources:         map[string]Source{},
		domainEntities:  map[string]map[string]Entity{},
		domainPlatforms: map[[2]string]map[string]Entity{},
		platforms:       map[string][]*Platform{},
		components:      map[string]*Component{},
		regTrack:        map[string][]*Base{},
		devTrack:        map[string][]*Base{},
		trCache:         map[[3]string]map[string]string{},
	}
	_, _ = h.Bus.Listen(registry.EventEntityRegistryUpdated, m.dispatchEntityRegistry, func(d *pyval.Dict) bool {
		id := d.Str("entity_id")
		if old, ok := d.GetStr("old_entity_id"); ok {
			id, _ = old.(string)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.regTrack[id]) > 0
	})
	_, _ = h.Bus.Listen(registry.EventDeviceRegistryUpdated, m.dispatchDeviceRegistry, func(d *pyval.Dict) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.devTrack[d.Str("device_id")]) > 0
	})
	m.restore = newRestoreData(m)
	m.setupEntityRestore()
	return m
}

// Hass returns the instance.
func (m *Manager) Hass() *core.Hass { return m.hass }

// Registries returns the registries.
func (m *Manager) Registries() *registry.Registries { return m.reg }

// Sources returns a copy of entity_sources and its entity ids in the
// dict's order.
func (m *Manager) Sources() ([]string, map[string]Source) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]Source, len(m.sources))
	maps.Copy(out, m.sources)
	ids := slices.SortedFunc(maps.Keys(out), func(a, b string) int { return cmp.Compare(out[a].added, out[b].added) })
	return ids, out
}

// Source returns the entity_sources entry of an entity.
func (m *Manager) Source(entityID string) (Source, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sources[entityID]
	return s, ok
}

// Component returns the entity component of a domain.
func (m *Manager) Component(domain string) *Component {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.components[domain]
}

// Platforms returns the entity platforms of an integration
// (async_get_platforms).
func (m *Manager) Platforms(integration string) []*Platform {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.platforms[integration])
}

// Entity returns an added entity by id, from any domain.
func (m *Manager) Entity(entityID string) Entity {
	d, _, _ := splitEntityID(entityID)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.domainEntities[d][entityID]
}

// UpdateEntity refreshes one entity and writes its state
// (entity_component.async_update_entity).
func (m *Manager) UpdateEntity(ctx context.Context, entityID string) {
	d, _, _ := splitEntityID(entityID)
	c := m.Component(d)
	if c == nil {
		m.log.Warn(fmt.Sprintf("Forced update failed. Component for %s not loaded.", entityID))
		return
	}
	e := c.Entity(entityID)
	if e == nil {
		m.log.Warn(fmt.Sprintf("Forced update failed. Entity %s not found.", entityID))
		return
	}
	UpdateState(ctx, e)
}

func (m *Manager) customize(entityID string) *pyval.Dict {
	if m.opts.Customize == nil {
		return nil
	}
	return m.opts.Customize(entityID)
}

func splitEntityID(id string) (domain, object string, ok bool) {
	for i := range len(id) {
		if id[i] == '.' {
			return id[:i], id[i+1:], i > 0 && i < len(id)-1
		}
	}
	return id, "", false
}

// Registry event routing (async_track_entity_registry_updated_event and
// async_track_device_registry_updated_event).

func (m *Manager) track(idx map[string][]*Base, key string, b *Base) func() {
	m.mu.Lock()
	idx[key] = append(idx[key], b)
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		l := idx[key]
		if i := slices.Index(l, b); i >= 0 {
			l = slices.Delete(slices.Clone(l), i, i+1)
		}
		if len(l) == 0 {
			delete(idx, key)
		} else {
			idx[key] = l
		}
	}
}

func (m *Manager) dispatchEntityRegistry(ev *core.Event) {
	id := ev.Data.Str("entity_id")
	if old, ok := ev.Data.GetStr("old_entity_id"); ok {
		id, _ = old.(string)
	}
	m.mu.Lock()
	l := slices.Clone(m.regTrack[id])
	m.mu.Unlock()
	for _, b := range l {
		m.safe("entity registry update", func() { b.registryUpdated(ev) })
	}
}

func (m *Manager) dispatchDeviceRegistry(ev *core.Event) {
	m.mu.Lock()
	l := slices.Clone(m.devTrack[ev.Data.Str("device_id")])
	m.mu.Unlock()
	for _, b := range l {
		m.safe("device registry update", func() { b.deviceRegistryUpdated(ev) })
	}
}

func (m *Manager) safe(what string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("Error handling "+what, "panic", r)
		}
	}()
	fn()
}

// Restored states (entity_registry._async_setup_entity_restore).

// WriteUnavailableState writes the "restored" unavailable state of a
// registry entry (RegistryEntry.write_unavailable_state).
func (m *Manager) WriteUnavailableState(e *registry.EntityEntry) {
	attrs := pyval.NewDict()
	_ = attrs.Set(AttrRestored, true)
	mergeInto(attrs, e.Capabilities)
	dc := e.OriginalDeviceClass
	if e.DeviceClass != nil && *e.DeviceClass != "" {
		dc = e.DeviceClass
	}
	if dc != nil {
		_ = attrs.Set(AttrDeviceClass, *dc)
	}
	icon := e.OriginalIcon
	if e.Icon != nil && *e.Icon != "" {
		icon = e.Icon
	}
	if icon != nil {
		_ = attrs.Set(AttrIcon, *icon)
	}
	if n := m.reg.Entities.LegacyFriendlyName(e); n != "" {
		_ = attrs.Set(AttrFriendlyName, n)
	}
	_ = attrs.Set(AttrSupportedFeatures, e.SupportedFeatures)
	if e.UnitOfMeasurement != nil {
		_ = attrs.Set(AttrUnitOfMeasurement, *e.UnitOfMeasurement)
	}
	if err := m.hass.States.Set(e.EntityID, StateUnavailable, attrs, core.SetOptions{}); err != nil {
		m.log.Error("writing unavailable state", "entity_id", e.EntityID, "error", err)
	}
}

func (m *Manager) removeRestoredState(entityID string, ctx *core.Context) bool {
	st := m.hass.States.Get(entityID)
	if st == nil {
		return false
	}
	if v, ok := st.Attributes.GetStr(AttrRestored); !ok || !pyval.Truthy(v) {
		return false
	}
	m.hass.States.Remove(entityID, ctx)
	return true
}

func (m *Manager) setupEntityRestore() {
	_, _ = m.hass.Bus.Listen(registry.EventEntityRegistryUpdated, func(ev *core.Event) {
		d := ev.Data
		id := d.Str("entity_id")
		if d.Str("action") == "remove" {
			m.removeRestoredState(id, ev.Context)
			return
		}
		had := false
		if old, ok := d.GetStr("old_entity_id"); ok {
			if s, _ := old.(string); s != "" {
				had = m.removeRestoredState(s, ev.Context)
			}
		}
		entry := m.reg.Entities.Get(id)
		if entry == nil || entry.Disabled() {
			m.removeRestoredState(id, ev.Context)
			return
		}
		if !had && !changed(d, "disabled_by") {
			return
		}
		if m.hass.States.Get(id) == nil {
			m.WriteUnavailableState(entry)
		}
	}, func(d *pyval.Dict) bool {
		switch d.Str("action") {
		case "remove":
			return true
		case "update":
			old, ok := d.GetStr("old_entity_id")
			return (ok && old != d.Str("entity_id")) || changed(d, "disabled_by")
		}
		return false
	})
	if m.hass.State().IsRunning() {
		return
	}
	m.hass.Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) {
		existing := map[string]bool{}
		for _, id := range m.hass.States.EntityIDs() {
			existing[id] = true
		}
		for _, e := range m.reg.Entities.List() {
			if existing[e.EntityID] || e.Disabled() {
				continue
			}
			m.WriteUnavailableState(e)
		}
	})
}

func changed(d *pyval.Dict, key string) bool {
	v, ok := d.GetStr("changes")
	if !ok {
		return false
	}
	c, ok := v.(*pyval.Dict)
	if !ok {
		return false
	}
	_, ok = c.GetStr(key)
	return ok
}

// Translations.

type translationSet struct {
	component, platform                 map[string]string
	objectIDComponent, objectIDPlatform map[string]string
	defaultLanguagePlatform             map[string]string
}

// nativeEntityIDs is languages.NATIVE_ENTITY_IDS: languages whose names
// are used to generate entity ids.
var nativeEntityIDs = map[string]bool{
	"af": true, "bs": true, "ca": true, "cs": true, "cy": true, "da": true,
	"de": true, "en": true, "en-GB": true, "eo": true, "es": true, "es-419": true,
	"et": true, "eu": true, "fi": true, "fr": true, "fy": true, "gl": true,
	"gsw": true, "hr": true, "hu": true, "id": true, "is": true, "it": true,
	"ka": true, "lb": true, "lt": true, "lv": true, "nb": true, "nl": true,
	"nn": true, "pl": true, "pt": true, "pt-BR": true, "ro": true, "sk": true,
	"sl": true, "sq": true, "sr-Latn": true, "sv": true, "tr": true,
}

func (m *Manager) translations(language, category, integration string) map[string]string {
	key := [3]string{language, category, integration}
	m.mu.Lock()
	t, ok := m.trCache[key]
	m.mu.Unlock()
	if ok {
		return t
	}
	t = m.opts.Translator(language, category, integration)
	if t == nil {
		t = map[string]string{}
	}
	m.mu.Lock()
	m.trCache[key] = t
	m.mu.Unlock()
	return t
}

func (m *Manager) loadTranslations(domain, platform string) translationSet {
	lang := m.opts.Language
	objLang := "en"
	if nativeEntityIDs[lang] {
		objLang = lang
	}
	return translationSet{
		component:               m.translations(lang, "entity_component", domain),
		platform:                m.translations(lang, "entity", platform),
		objectIDComponent:       m.translations(objLang, "entity_component", domain),
		objectIDPlatform:        m.translations(objLang, "entity", platform),
		defaultLanguagePlatform: m.translations("en", "entity", platform),
	}
}

// EmbeddedTranslations is the default Translator: the English strings.json
// files embedded by hagen, for every language.
func EmbeddedTranslations(_, category, integration string) map[string]string {
	b, ok := metadata.File(integration, "strings.json")
	if !ok {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		return nil
	}
	out := map[string]string{}
	if sub, ok := root[category].(map[string]any); ok {
		flatten(out, "component."+integration+"."+category, sub)
	}
	return out
}

func flatten(out map[string]string, prefix string, v map[string]any) {
	for k, val := range v {
		switch val := val.(type) {
		case string:
			out[prefix+"."+k] = val
		case map[string]any:
			flatten(out, prefix+"."+k, val)
		}
	}
}

// EntityOptions returns the registry options of an entity, nil when it is
// not registered (template.Entities).
func (m *Manager) EntityOptions(entityID string) *pyval.Dict {
	if e := m.reg.Entities.Get(entityID); e != nil {
		return e.Options
	}
	return nil
}

// IntegrationEntities returns the entities an integration added, in the
// order they were added (template.Entities).
func (m *Manager) IntegrationEntities(domain string) []string {
	type item struct {
		id    string
		added uint64
	}
	m.mu.Lock()
	var items []item
	for id, s := range m.sources {
		if s.Domain == domain {
			items = append(items, item{id: id, added: s.added})
		}
	}
	m.mu.Unlock()
	slices.SortFunc(items, func(a, b item) int { return cmp.Compare(a.added, b.added) })
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.id
	}
	return out
}

// EntityDomain returns the integration that added an entity, "" when
// unknown (template.Entities).
func (m *Manager) EntityDomain(entityID string) string {
	s, _ := m.Source(entityID)
	return s.Domain
}
