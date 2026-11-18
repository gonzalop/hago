// Package person is the person component: people from the person
// storage collection, as entities that follow their device trackers.
package person

import (
	"context"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "person"

const homeZone = "zone.home"

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

// trackers is EnsureList + cv.entities_domain("device_tracker").
func trackers(v any) (any, error) {
	lv, err := schema.EnsureList(v)
	if err != nil {
		return nil, err
	}
	l, err := entity.EntityIDs(lv)
	if err != nil {
		return nil, err
	}
	for _, id := range l.(*pyval.List).Items {
		if d, _, _ := strings.Cut(id.(string), "."); d != "device_tracker" {
			return nil, schema.Errorf("Entity ID '" + id.(string) + "' does not belong to domain 'device_tracker'")
		}
	}
	return l, nil
}

func nonEmptyStr(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("expected str")
	}
	if s == "" {
		return nil, schema.Errorf("value must not be empty")
	}
	return s, nil
}

func strOrNone(v any) (any, error) {
	if _, ok := v.(string); ok || v == nil {
		return v, nil
	}
	return nil, schema.Errorf("expected str or None")
}

var (
	createFields = []schema.Field{
		schema.F(schema.Required("name"), nonEmptyStr),
		schema.F(schema.Optional("user_id"), strOrNone),
		schema.F(schema.Default("device_trackers", pyval.NewList()), trackers),
		schema.F(schema.Optional("picture"), strOrNone),
	}
	updateFields = []schema.Field{
		schema.F(schema.Optional("name"), nonEmptyStr),
		schema.F(schema.Optional("user_id"), strOrNone),
		schema.F(schema.Default("device_trackers", pyval.NewList()), trackers),
		schema.F(schema.Optional("picture"), strOrNone),
	}
	createSchema = schema.NewDict(schema.PreventExtra, createFields...)
	updateSchema = schema.NewDict(schema.PreventExtra, updateFields...)
)

// Person is a person entity (RestoreEntity).
type Person struct {
	entity.Base
	entity.Restore
	editable bool

	mu       sync.Mutex
	config   *pyval.Dict
	state    any
	source   any
	lat, lon any
	gps      any
	inZones  *pyval.List
	unsub    func()
}

func newPerson(config *pyval.Dict) *Person {
	p := &Person{editable: true, inZones: pyval.NewList()}
	id := pyval.Str(get(config, "id"))
	p.Attr.UniqueID = &id
	p.Attr.ShouldPoll = entity.Set(false)
	p.setConfig(config)
	return p
}

func (p *Person) setConfig(config *pyval.Dict) {
	p.mu.Lock()
	p.config = config
	p.mu.Unlock()
	name := pyval.Str(get(config, "name"))
	p.Attr.Name = entity.Set(&name)
	p.Attr.EntityPicture = nil
	if pic, ok := get(config, "picture").(string); ok {
		p.Attr.EntityPicture = &pic
	}
}

// State is the state of the latest device tracker.
func (p *Person) State() any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// trackerIDs returns the configured device trackers; callers hold p.mu.
func (p *Person) trackerIDs() []string {
	l, _ := get(p.config, "device_trackers").(*pyval.List)
	var out []string
	if l != nil {
		for _, x := range l.Items {
			out = append(out, x.(string))
		}
	}
	return out
}

// parseSource is _parse_source_state.
func (p *Person) parseSource(s *core.State, lat, lon, gps, inZones any) {
	p.state, p.source, p.lat, p.lon, p.gps = s.State, s.EntityID, lat, lon, gps
	p.inZones = pyval.NewList()
	if l, ok := inZones.(*pyval.List); ok {
		p.inZones = l
	}
	if inZones == nil && s.State == "home" {
		if home := p.Hass().States.Get(homeZone); home != nil {
			p.inZones = pyval.NewList(homeZone)
			if lat == nil && lon == nil {
				p.lat, p.lon = get(home.Attributes, "latitude"), get(home.Attributes, "longitude")
			}
		}
	}
}

// extraAttrs is _update_extra_state_attributes.
func (p *Person) extraAttrs() {
	p.mu.Lock()
	defer p.mu.Unlock()
	trk := pyval.NewList()
	for _, t := range p.trackerIDs() {
		trk.Items = append(trk.Items, t)
	}
	d := pyval.DictOf("editable", p.editable, "id", get(p.config, "id"), "device_trackers", trk, "in_zones", p.inZones)
	for _, kv := range []struct {
		k string
		v any
	}{{"latitude", p.lat}, {"longitude", p.lon}, {"gps_accuracy", p.gps}, {"source", p.source}, {"user_id", get(p.config, "user_id")}} {
		if kv.v != nil {
			_ = d.Set(kv.k, kv.v)
		}
	}
	p.Attr.ExtraStateAttributes = entity.Set(d)
}

// updateState is _update_state: the most recent connected, legacy-home,
// GPS or other tracker state wins, in that order.
func (p *Person) updateState() {
	h := p.Hass()
	var connected, home, gpsS, notHome *core.State
	latest := func(prev, cur *core.State) *core.State {
		if prev == nil || cur.LastUpdated.After(prev.LastUpdated) {
			return cur
		}
		return prev
	}
	p.mu.Lock()
	ids := p.trackerIDs()
	p.mu.Unlock()
	for _, id := range ids {
		s := h.States.Get(id)
		if s == nil || s.State == core.StateUnknown || s.State == "unavailable" {
			continue
		}
		switch {
		case get(s.Attributes, "tracking_type") == "connection" && pyval.Truthy(get(s.Attributes, "in_zones")):
			connected = latest(connected, s)
		case get(s.Attributes, "source_type") == "gps":
			gpsS = latest(gpsS, s)
		case s.State == "home":
			home = latest(home, s)
		default:
			notHome = latest(notHome, s)
		}
	}
	src := connected
	for _, s := range []*core.State{home, gpsS, notHome} {
		if src == nil {
			src = s
		}
	}
	entity.Apply(p, func() {
		p.mu.Lock()
		if src != nil {
			a := src.Attributes
			inZones, _ := a.GetStr("in_zones")
			p.parseSource(src, get(a, "latitude"), get(a, "longitude"), get(a, "gps_accuracy"), inZones)
		} else {
			p.state, p.source, p.lat, p.lon, p.gps, p.inZones = nil, nil, nil, nil, nil, pyval.NewList()
		}
		p.mu.Unlock()
		p.extraAttrs()
	})
}

// track subscribes to the person's device trackers (_async_update_config).
func (p *Person) track() {
	p.mu.Lock()
	if p.unsub != nil {
		p.unsub()
		p.unsub = nil
	}
	ids := p.trackerIDs()
	p.mu.Unlock()
	if len(ids) > 0 {
		unsub := p.Hass().TrackStateChangeEvent(ids, func(*core.Event) { p.updateState() })
		p.mu.Lock()
		p.unsub = unsub
		p.mu.Unlock()
	}
	p.updateState()
}

// AddedToHass restores the last state and follows the device trackers.
func (p *Person) AddedToHass(context.Context) error {
	if s := p.LastState(); s != nil {
		p.mu.Lock()
		inZones, _ := s.Attributes.GetStr("in_zones")
		p.parseSource(s, get(s.Attributes, "latitude"), get(s.Attributes, "longitude"),
			get(s.Attributes, "gps_accuracy"), inZones)
		p.mu.Unlock()
	}
	p.OnRemove(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.unsub != nil {
			p.unsub()
			p.unsub = nil
		}
	})
	// Integrations are set up before hago starts; device trackers are
	// there once it runs (EVENT_HOMEASSISTANT_START in HA).
	if p.Hass().State().IsRunning() {
		p.track()
	} else {
		p.Hass().Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) { p.track() })
		entity.Apply(p, p.extraAttrs)
	}
	return nil
}

// UpdateConfig is async_update_config: one state write, by track.
func (p *Person) UpdateConfig(config *pyval.Dict) {
	p.Mutate(func() { p.setConfig(config) })
	p.track()
}

// Setup sets up the person component (async_setup).
//
// shortcut: persons from configuration.yaml and the storage version 1
// migration are not supported, so the reload service finds no YAML
// persons and changes nothing; pictures need image_upload, so
// update_own_profile only changes the name.
func Setup(h *core.Hass, m *entity.Manager, am *auth.Manager, ws *wsapi.API) (*collection.Collection, error) {
	comp := m.NewComponent(Domain, 0)
	am.RegisterAdminService(Domain, "reload", nil, func(*core.ServiceCall) error { return nil })
	var coll *collection.Collection
	validateUser := func(id string, current any) error {
		if id == "" || id == current {
			return nil
		}
		if am.User(id) == nil {
			return &collection.ValueError{Msg: "User does not exist"}
		}
		for _, p := range coll.Items() {
			if get(p, "user_id") == id {
				return &collection.ValueError{Msg: "User already taken"}
			}
		}
		return nil
	}
	coll = collection.New(storage.New(h, 2, 1, Domain, storage.Options{}), collection.Hooks{
		Create: func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := createSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			out := v.(*pyval.Dict)
			if uid, ok := get(out, "user_id").(string); ok {
				if err := validateUser(uid, nil); err != nil {
					return nil, err
				}
			}
			return out, nil
		},
		SuggestedID: func(d *pyval.Dict) string { return pyval.Str(get(d, "name")) },
		Update: func(item, d *pyval.Dict) (*pyval.Dict, error) {
			v, err := updateSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			upd := v.(*pyval.Dict)
			if uid, ok := get(upd, "user_id").(string); ok {
				if err := validateUser(uid, get(item, "user_id")); err != nil {
					return nil, err
				}
			}
			out := item.Copy()
			for i := range upd.Len() {
				k, val := upd.At(i)
				_ = out.Set(k, val)
			}
			return out, nil
		},
		LoadData: func(s *storage.Store) (any, error) {
			v, err := s.Load()
			if d, ok := v.(*pyval.Dict); ok { // a past onboarding bug stored None
				items, _ := get(d, "items").(*pyval.List)
				if items != nil {
					for _, it := range items.Items {
						if p, ok := it.(*pyval.Dict); ok && get(p, "device_trackers") == nil {
							_ = p.Set("device_trackers", pyval.NewList())
						}
					}
				}
			}
			return v, err
		},
	}, nil)
	collection.SyncEntities(coll, m, comp, func(item *pyval.Dict) collection.Entity { return newPerson(item) })
	if err := coll.Load(); err != nil {
		return nil, err
	}
	coll.Register(ws, collection.WS{Prefix: Domain, Model: Domain, CreateFields: createFields, UpdateFields: updateFields,
		List: &wsapi.Command{Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			l := pyval.NewList()
			for _, it := range coll.Items() {
				l.Items = append(l.Items, it)
			}
			c.SendResult(msg.ID, pyval.DictOf("storage", l, "config", pyval.NewList()))
			return nil
		}}})
	registerOwnProfile(ws, coll, am)
	// A removed device tracker leaves the persons that follow it.
	if _, err := h.Bus.Listen("entity_registry_updated", func(ev *core.Event) {
		id := pyval.Str(get(ev.Data, "entity_id"))
		for _, p := range coll.Items() {
			l, _ := get(p, "device_trackers").(*pyval.List)
			if l == nil {
				continue
			}
			keep := pyval.NewList()
			for _, t := range l.Items {
				if t != id {
					keep.Items = append(keep.Items, t)
				}
			}
			if len(keep.Items) != len(l.Items) {
				_, _ = coll.Update(pyval.Str(get(p, "id")), pyval.DictOf("device_trackers", keep))
			}
		}
	}, func(d *pyval.Dict) bool {
		id, _ := get(d, "entity_id").(string)
		return get(d, "action") == "remove" && strings.HasPrefix(id, "device_tracker.")
	}); err != nil {
		return nil, err
	}
	if _, err := h.Bus.Listen(auth.EventUserRemoved, func(ev *core.Event) {
		uid := get(ev.Data, "user_id")
		for _, p := range coll.Items() {
			if get(p, "user_id") == uid {
				_, _ = coll.Update(pyval.Str(get(p, "id")), pyval.DictOf("user_id", nil))
			}
		}
	}, nil); err != nil {
		return nil, err
	}
	return coll, nil
}

// ownError is a person HomeAssistantError; without cached exception
// translations its message is the key, as in HA.
type ownError struct{ key string }

func (e *ownError) Error() string { return e.key }

func (e *ownError) Translation() *core.Translation {
	return &core.Translation{Domain: Domain, Key: e.key}
}

func registerOwnProfile(ws *wsapi.API, coll *collection.Collection, am *auth.Manager) {
	stripNonEmpty := func(v any) (any, error) {
		s, ok := v.(string)
		if !ok {
			return nil, schema.Errorf("expected str")
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, schema.Errorf("value must not be empty")
		}
		return s, nil
	}
	ws.Register(&wsapi.Command{Type: "person/update_own_profile", Async: true, Fields: []schema.Field{
		schema.F(schema.Optional("name"), stripNonEmpty), schema.F(schema.Optional("picture"), strOrNone),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		u := c.User
		if u.SystemGenerated {
			return &ownError{"system_generated_user"}
		}
		var person *pyval.Dict
		for _, it := range coll.Items() {
			if get(it, "user_id") == u.ID {
				person = it
				break
			}
		}
		if m.Has("picture") {
			if person == nil {
				return &ownError{"no_person_linked"}
			}
			if m.Get("picture") != nil {
				return &ownError{"invalid_picture"} // no image_upload yet
			}
		}
		if m.Has("name") {
			if n := u.Name(); n == nil || *n != m.Str("name") {
				name := m.Str("name")
				if err := am.UpdateUser(u, auth.UserUpdate{Name: &name}); err != nil {
					return err
				}
			}
		}
		var result any
		if person != nil {
			upd := pyval.NewDict()
			for _, k := range []string{"name", "picture"} {
				if m.Has(k) {
					_ = upd.Set(k, m.Get(k))
				}
			}
			result = person
			if upd.Len() > 0 {
				_ = upd.Set("device_trackers", get(person, "device_trackers"))
				p, err := coll.Update(pyval.Str(get(person, "id")), upd)
				if err != nil {
					return err
				}
				result = p
			}
		}
		var name any
		if n := u.Name(); n != nil {
			name = *n
		}
		c.SendResult(m.ID, pyval.DictOf("user_name", name, "person", result))
		return nil
	}})
}
