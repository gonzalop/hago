// Package homeassistant is the homeassistant (core) integration.
package homeassistant

import (
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the integration's domain.
const Domain = "homeassistant"

var knownAssistants = []any{"cloud.alexa", "cloud.google_assistant", "conversation"}

const saveDelay = 10 * time.Second

var defaultExposedDomains = map[string]bool{"climate": true, "cover": true, "fan": true, "humidifier": true,
	"light": true, "media_player": true, "scene": true, "switch": true, "todo": true, "vacuum": true,
	"water_heater": true}

var defaultExposedDeviceClasses = map[string]map[string]bool{
	"binary_sensor": {"door": true, "garage_door": true, "lock": true, "motion": true, "opening": true,
		"presence": true, "window": true},
	"sensor": {"aqi": true, "carbon_monoxide": true, "carbon_dioxide": true, "humidity": true, "pm10": true,
		"pm25": true, "temperature": true, "volatile_organic_compounds": true},
}

// ExposedEntities controls which entities are exposed to voice
// assistants. Settings of registered entities are kept in their entity
// registry options; those of other entities in
// .storage/homeassistant.exposed_entities.
//
// shortcut: the legacy records of unregistered entities are never purged
// (HA drops them after 30 days without a state), and their orphan
// timestamps are not kept. Nothing listens for setting changes, as hago
// has no assistants yet; of conversation, only its default agent's storing
// of the default exposure of new entities is done (TrackConversation).
type ExposedEntities struct {
	hass     *core.Hass
	entities *registry.EntityRegistry
	store    *storage.Store

	mu         sync.Mutex
	assistants *pyval.Dict // assistant: expose_new
	legacy     *pyval.Dict // entity_id: {assistant: options}
}

// SetupExposedEntities loads the store and registers the websocket
// commands (ExposedEntities.async_initialize).
func SetupExposedEntities(h *core.Hass, er *registry.EntityRegistry, ws *wsapi.API) (*ExposedEntities, error) {
	e := &ExposedEntities{hass: h, entities: er, assistants: pyval.NewDict(), legacy: pyval.NewDict(),
		store: storage.New(h, 1, 1, Domain+".exposed_entities", storage.Options{})}
	v, err := e.store.Load()
	if err != nil {
		return nil, err
	}
	if d, ok := v.(*pyval.Dict); ok {
		if a, ok := d.GetStr("assistants"); ok {
			ad, _ := a.(*pyval.Dict)
			for i := range ad.Len() {
				k, p := ad.At(i)
				pd, _ := p.(*pyval.Dict)
				on, _ := pd.GetStr("expose_new")
				_ = e.assistants.Set(k, on == true)
			}
		}
		if x, ok := d.GetStr("exposed_entities"); ok {
			xd, _ := x.(*pyval.Dict)
			for i := range xd.Len() {
				k, p := xd.At(i)
				pd, _ := p.(*pyval.Dict)
				a, _ := pd.GetStr("assistants")
				if ad, ok := a.(*pyval.Dict); ok {
					_ = e.legacy.Set(k, ad)
				}
			}
		}
	}
	e.registerWS(ws)
	return e, nil
}

func (e *ExposedEntities) scheduleSave() {
	e.store.DelaySave(func() any {
		e.mu.Lock()
		defer e.mu.Unlock()
		a := pyval.NewDict()
		for i := range e.assistants.Len() {
			k, on := e.assistants.At(i)
			_ = a.Set(k, pyval.DictOf("expose_new", on))
		}
		x := pyval.NewDict()
		for i := range e.legacy.Len() {
			k, ad := e.legacy.At(i)
			_ = x.Set(k, pyval.DictOf("assistants", ad.(*pyval.Dict).Copy()))
		}
		return pyval.DictOf("assistants", a, "exposed_entities", x)
	}, saveDelay)
}

// ExposeNew is async_get_expose_new_entities.
func (e *ExposedEntities) ExposeNew(assistant string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if on, ok := e.assistants.GetStr(assistant); ok {
		return on == true
	}
	return assistant == "conversation"
}

// SetExposeNew is async_set_expose_new_entities.
func (e *ExposedEntities) SetExposeNew(assistant string, on bool) {
	e.mu.Lock()
	_ = e.assistants.Set(assistant, on)
	e.mu.Unlock()
	e.scheduleSave()
}

// settings is the {assistant: options} of an entity: its registry options
// when registered, else its legacy record; nil when it has neither.
func (e *ExposedEntities) settings(entityID string) *pyval.Dict {
	if r := e.entities.Get(entityID); r != nil {
		return asDict(r.Options)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if a, ok := e.legacy.GetStr(entityID); ok {
		return a.(*pyval.Dict)
	}
	return nil
}

// asDict is v as a dict, empty when it is not one.
func asDict(v any) *pyval.Dict {
	if d, ok := v.(*pyval.Dict); ok && d != nil {
		return d
	}
	return pyval.NewDict()
}

func option(settings *pyval.Dict, assistant, key string) any {
	if settings == nil {
		return nil
	}
	o, _ := settings.GetStr(assistant)
	v, _ := asDict(o).GetStr(key)
	return v
}

// withOption is options | {key: value}, or nil when options already
// has that value.
func withOption(options *pyval.Dict, key string, value any) *pyval.Dict {
	if v, ok := options.GetStr(key); ok && pyval.Equal(v, value) {
		return nil
	}
	n := options.Copy()
	_ = n.Set(key, value)
	return n
}

// ShouldExpose is async_get_should_expose: the stored setting, else the
// default; the default is not stored.
func (e *ExposedEntities) ShouldExpose(assistant, entityID string) bool {
	if v := option(e.settings(entityID), assistant, "should_expose"); v != nil {
		return v == true
	}
	return e.ExposeNew(assistant) && e.defaultExposed(entityID)
}

// ExposeDefault is async_should_expose: the stored setting, else the
// default, which is then stored.
func (e *ExposedEntities) ExposeDefault(assistant, entityID string) bool {
	if v := option(e.settings(entityID), assistant, "should_expose"); v != nil {
		return v == true
	}
	on := e.ExposeNew(assistant) && e.defaultExposed(entityID)
	if err := e.SetOption(assistant, entityID, "should_expose", on); err != nil {
		e.hass.Log.Error("Storing the exposure of "+entityID+" failed", "error", err)
	}
	return on
}

// TrackConversation is what conversation's async_setup_default_agent does
// for exposure: once started, the default exposure of every entity with a
// state, and then of each new one, is stored.
func (e *ExposedEntities) TrackConversation() {
	e.hass.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
		for _, s := range e.hass.States.All() {
			e.ExposeDefault("conversation", s.EntityID)
		}
		e.hass.TrackStateAddedDomain([]string{core.MatchAll}, func(ev *core.Event) {
			id, _ := ev.Data.GetStr("entity_id")
			e.ExposeDefault("conversation", pyval.Str(id))
		})
	})
}

// defaultExposed is _is_default_exposed.
func (e *ExposedEntities) defaultExposed(entityID string) bool {
	r := e.entities.Get(entityID)
	if r != nil && (r.EntityCategory != nil || r.HiddenBy != nil) {
		return false
	}
	domain, _, _ := core.SplitEntityID(entityID)
	if defaultExposedDomains[domain] {
		return true
	}
	classes := defaultExposedDeviceClasses[domain]
	if classes == nil {
		return false
	}
	// get_device_class: the state's, else the registry's.
	var dc any
	if s := e.hass.States.Get(entityID); s != nil {
		dc, _ = s.Attributes.GetStr("device_class")
	} else if r == nil {
		return false // unknown entity
	} else if r.DeviceClass != nil {
		dc = *r.DeviceClass
	} else if r.OriginalDeviceClass != nil {
		dc = *r.OriginalDeviceClass
	}
	s, _ := dc.(string)
	return classes[s]
}

// SetOption is async_set_assistant_option.
func (e *ExposedEntities) SetOption(assistant, entityID, key string, value any) error {
	e.mu.Lock() // one read-modify-write at a time
	defer e.mu.Unlock()
	if r := e.entities.Get(entityID); r != nil {
		o, _ := asDict(r.Options).GetStr(assistant)
		if n := withOption(asDict(o), key, value); n != nil {
			_, err := e.entities.UpdateEntityOptions(r.EntityID, assistant, n)
			return err
		}
		return nil
	}
	a, _ := e.legacy.GetStr(entityID)
	ad := asDict(a).Copy()
	o, _ := ad.GetStr(assistant)
	if n := withOption(asDict(o), key, value); n != nil {
		_ = ad.Set(assistant, n)
		_ = e.legacy.Set(entityID, ad)
		e.scheduleSave()
	}
	return nil
}

// exposedTo is async_get_entity_settings reduced to the known assistants
// an entity is exposed to.
func (e *ExposedEntities) exposedTo(entityID string) *pyval.Dict {
	s := e.settings(entityID)
	out := pyval.NewDict()
	for _, a := range knownAssistants {
		if option(s, a.(string), "should_expose") == true {
			_ = out.Set(a, true)
		}
	}
	return out
}

func (e *ExposedEntities) registerWS(ws *wsapi.API) {
	assistant := schema.In(knownAssistants...)
	ws.Register(&wsapi.Command{Type: "homeassistant/expose_entity", Admin: true, Fields: []schema.Field{
		schema.F(schema.Required("assistants"), schema.ListOf(assistant)),
		schema.F(schema.Required("entity_ids"), schema.ListOf(schema.Str)),
		schema.F(schema.Required("should_expose"), schema.Bool),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		expose := m.Get("should_expose").(bool)
		changed := pyval.NewList()
		for _, id := range m.Get("entity_ids").(*pyval.List).Items {
			ch := false
			for _, a := range m.Get("assistants").(*pyval.List).Items {
				if e.ShouldExpose(a.(string), id.(string)) != expose {
					ch = true
				}
				if err := e.SetOption(a.(string), id.(string), "should_expose", expose); err != nil {
					return err
				}
			}
			if ch {
				changed.Items = append(changed.Items, id)
			}
		}
		c.SendResult(m.ID, pyval.DictOf("changed_entity_ids", changed))
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "homeassistant/expose_entity/list", Admin: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			e.mu.Lock()
			ids := make([]string, 0, e.legacy.Len())
			for i := range e.legacy.Len() {
				k, _ := e.legacy.At(i)
				ids = append(ids, k.(string))
			}
			e.mu.Unlock()
			for _, r := range e.entities.List() {
				ids = append(ids, r.EntityID) // a repeated id keeps its first place
			}
			out := pyval.NewDict()
			for _, id := range ids {
				if to := e.exposedTo(id); to.Len() > 0 {
					_ = out.Set(id, to)
				}
			}
			c.SendResult(m.ID, pyval.DictOf("exposed_entities", out))
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "homeassistant/expose_new_entities/get", Admin: true, Fields: []schema.Field{
		schema.F(schema.Required("assistant"), assistant),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.SendResult(m.ID, pyval.DictOf("expose_new", e.ExposeNew(m.Str("assistant"))))
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "homeassistant/expose_new_entities/set", Admin: true, Fields: []schema.Field{
		schema.F(schema.Required("assistant"), assistant),
		schema.F(schema.Required("expose_new"), schema.Bool),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		e.SetExposeNew(m.Str("assistant"), m.Get("expose_new").(bool))
		c.SendResult(m.ID, nil)
		return nil
	}})
}
