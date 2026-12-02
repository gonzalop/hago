// Package person is the person component: people from configuration.yaml
// and the person storage collection, as entities that follow their device
// trackers.
package person

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/components/persistentnotification"
	"github.com/gonzalop/hago/internal/config"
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

	// personSchema is PERSON_SCHEMA, a person in configuration.yaml.
	personSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("id"), schema.String),
		schema.F(schema.Required("name"), schema.String),
		schema.F(schema.Optional("user_id"), schema.String),
		schema.F(schema.Default("device_trackers", pyval.NewList()), trackers),
		schema.F(schema.Optional("picture"), schema.String),
	)
	// configSchema is CONFIG_SCHEMA: the person section, a list of persons.
	configSchema = func(c any) (any, error) {
		sec, ok := c.(*pyval.Dict).GetStr(Domain)
		if !ok {
			return pyval.NewList(), nil
		}
		out, err := schema.All(schema.EnsureList, schema.RemoveFalsy, schema.ListOf(personSchema.Validate))(sec)
		if err != nil {
			return nil, schema.Prepend(err, Domain)
		}
		return out, nil
	}
)

// Check is CONFIG_SCHEMA for check_config.
func Check(cfg *config.Config) (any, error) { return configSchema(cfg.Data) }

// Person is a person entity (RestoreEntity).
type Person struct {
	entity.Base
	entity.Restore
	editable bool

	mu         sync.Mutex
	config     *pyval.Dict
	state      any
	source     any
	lat, lon   any
	gps        any
	inZones    *pyval.List
	unsub      func()
	unsubStart func()
	removed    bool
}

// UnrecordedAttributes implements entity.UnrecordedAttributes
// (PersonEntity's _entity_component_unrecorded_attributes).
func (*Person) UnrecordedAttributes() []string { return []string{"device_trackers"} }

func newPerson(config *pyval.Dict, editable bool) *Person {
	p := &Person{editable: editable, inZones: pyval.NewList()}
	id := pyval.Str(config.Value("id"))
	p.Attr.UniqueID = &id
	p.Attr.ShouldPoll = entity.Set(false)
	p.setConfig(config)
	return p
}

func (p *Person) setConfig(config *pyval.Dict) {
	p.mu.Lock()
	p.config = config
	p.mu.Unlock()
	name := pyval.Str(config.Value("name"))
	p.Attr.Name = entity.Set(&name)
	p.Attr.EntityPicture = nil
	if pic, ok := config.Value("picture").(string); ok {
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
	l, _ := p.config.Value("device_trackers").(*pyval.List)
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
				p.lat, p.lon = home.Attributes.Value("latitude"), home.Attributes.Value("longitude")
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
	d := pyval.DictOf("editable", p.editable, "id", p.config.Value("id"), "device_trackers", trk, "in_zones", p.inZones)
	for _, kv := range []struct {
		k string
		v any
	}{{"latitude", p.lat}, {"longitude", p.lon}, {"gps_accuracy", p.gps}, {"source", p.source}, {"user_id", p.config.Value("user_id")}} {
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
		case s.Attributes.Value("tracking_type") == "connection" && pyval.Truthy(s.Attributes.Value("in_zones")):
			connected = latest(connected, s)
		case s.Attributes.Value("source_type") == "gps":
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
			p.parseSource(src, a.Value("latitude"), a.Value("longitude"), a.Value("gps_accuracy"), inZones)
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
	if p.removed {
		p.mu.Unlock()
		return
	}
	prev := p.unsub
	p.unsub = nil
	ids := p.trackerIDs()
	p.mu.Unlock()
	if prev != nil {
		prev()
	}
	if len(ids) > 0 {
		unsub := p.Hass().TrackStateChangeEvent(ids, func(*core.Event) { p.updateState() })
		p.mu.Lock()
		if p.removed {
			p.mu.Unlock()
			unsub()
			return
		}
		displaced := p.unsub
		p.unsub = unsub
		p.mu.Unlock()
		if displaced != nil {
			displaced()
		}
	}
	p.updateState()
}

// AddedToHass restores the last state and follows the device trackers.
func (p *Person) AddedToHass(context.Context) error {
	if s := p.LastState(); s != nil {
		p.mu.Lock()
		inZones, _ := s.Attributes.GetStr("in_zones")
		p.parseSource(s, s.Attributes.Value("latitude"), s.Attributes.Value("longitude"),
			s.Attributes.Value("gps_accuracy"), inZones)
		p.mu.Unlock()
	}
	p.OnRemove(func() {
		p.mu.Lock()
		p.removed = true
		unsub := p.unsub
		p.unsub = nil
		unsubStart := p.unsubStart
		p.unsubStart = nil
		p.mu.Unlock()
		if unsub != nil {
			unsub()
		}
		if unsubStart != nil {
			unsubStart()
		}
	})
	// Integrations are set up before hago starts; device trackers are
	// there once it runs (EVENT_HOMEASSISTANT_START in HA).
	if p.Hass().State().IsRunning() {
		p.track()
	} else {
		unsubStart := p.Hass().Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) { p.track() })
		p.mu.Lock()
		if p.removed {
			p.mu.Unlock()
			unsubStart()
		} else {
			p.unsubStart = unsubStart
			p.mu.Unlock()
		}
		entity.Apply(p, p.extraAttrs)
	}
	return nil
}

// UpdateConfig is async_update_config: one state write, by track.
func (p *Person) UpdateConfig(config *pyval.Dict) {
	p.Mutate(func() { p.setConfig(config) })
	p.track()
}

// Options are what Setup needs.
type Options struct {
	Entities      *entity.Manager
	Auth          *auth.Manager
	WS            *wsapi.API
	Notifications *persistentnotification.Notifications
	// YAML is configuration.yaml; Load reads it again, for reload.
	YAML *config.Config
	Load func() (*config.Config, error)
}

// filterYAML is filter_yaml_data: the persons whose user exists; the
// others are logged and listed in a notification.
func filterYAML(o Options, log *slog.Logger, conf any) []*pyval.Dict {
	var out []*pyval.Dict
	var invalid []string
	for _, x := range conf.(*pyval.List).Items {
		p := x.(*pyval.Dict)
		if uid, ok := p.Value("user_id").(string); ok && o.Auth.User(uid) == nil {
			id := pyval.Str(p.Value("id"))
			log.Error("Invalid user_id detected for person " + id)
			invalid = append(invalid, "- Person "+pyval.Str(p.Value("name"))+" (id: "+id+") points at invalid user "+uid)
			continue
		}
		out = append(out, p)
	}
	if len(invalid) > 0 {
		o.Notifications.Notify("\nThe following persons point at invalid users:\n"+strings.Join(invalid, "- ")+"\n            ",
			"Invalid Person Configuration", Domain)
	}
	return out
}

// Setup sets up the person component (async_setup). It returns nil,
// having logged why, when the person section is invalid.
//
// shortcut: pictures need image_upload, so update_own_profile only
// changes the name.
func Setup(o Options) (*collection.Collection, error) {
	m, am, ws := o.Entities, o.Auth, o.WS
	h := m.Hass()
	conf, ok := o.YAML.ProcessSetup(h.Log, Domain, configSchema)
	if !ok {
		return nil, nil
	}
	comp := m.NewComponent(Domain, 0)
	ids := &collection.IDManager{}
	yamlColl := collection.NewYAML(ids)
	var coll *collection.Collection
	validateUser := func(id string, current any) error {
		if id == "" || id == current {
			return nil
		}
		if am.User(id) == nil {
			return &collection.ValueError{Msg: "User does not exist"}
		}
		for _, p := range append(coll.Items(), yamlColl.Items()...) {
			if p.Value("user_id") == id {
				return &collection.ValueError{Msg: "User already taken"}
			}
		}
		return nil
	}
	coll = collection.New(storage.New(h, 2, 1, Domain, storage.Options{
		Migrate: func(oldMajor, _ int, oldData any) (any, error) {
			if oldMajor < 2 {
				if d, ok := oldData.(*pyval.Dict); ok {
					persons, _ := d.GetStr("persons")
					if persons == nil {
						persons = pyval.NewList()
					}
					return pyval.DictOf("items", persons), nil
				}
			}
			return oldData, nil
		},
	}), collection.Hooks{
		Create: func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := createSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			out := v.(*pyval.Dict)
			if uid, ok := out.Value("user_id").(string); ok {
				if err := validateUser(uid, nil); err != nil {
					return nil, err
				}
			}
			return out, nil
		},
		SuggestedID: func(d *pyval.Dict) string { return pyval.Str(d.Value("name")) },
		Update: func(item, d *pyval.Dict) (*pyval.Dict, error) {
			v, err := updateSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			upd := v.(*pyval.Dict)
			if uid, ok := upd.Value("user_id").(string); ok {
				if err := validateUser(uid, item.Value("user_id")); err != nil {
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
				items, _ := d.Value("items").(*pyval.List)
				if items != nil {
					for _, it := range items.Items {
						if p, ok := it.(*pyval.Dict); ok && p.Value("device_trackers") == nil {
							_ = p.Set("device_trackers", pyval.NewList())
						}
					}
				}
			}
			return v, err
		},
	}, ids)
	collection.SyncEntities(yamlColl, m, comp, func(item *pyval.Dict) collection.Entity { return newPerson(item, false) })
	collection.SyncEntities(coll, m, comp, func(item *pyval.Dict) collection.Entity { return newPerson(item, true) })
	yamlLog := h.Log.With("component", Domain)
	yamlColl.LoadYAML(yamlLog, filterYAML(o, h.Log, conf))
	if err := coll.Load(); err != nil {
		return nil, err
	}
	coll.Register(ws, collection.WS{Prefix: Domain, Model: Domain, CreateFields: createFields, UpdateFields: updateFields,
		List: &wsapi.Command{Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			list := func(c *collection.Collection) *pyval.List {
				l := pyval.NewList()
				for _, it := range c.Items() {
					l.Items = append(l.Items, it)
				}
				return l
			}
			c.SendResult(msg.ID, pyval.DictOf("storage", list(coll), "config", list(yamlColl)))
			return nil
		}}})
	registerOwnProfile(ws, coll, yamlColl, am)
	// _async_reload_yaml
	am.RegisterAdminService(Domain, "reload", nil, func(*core.ServiceCall) error {
		c, err := o.Load()
		if err != nil {
			return config.LoadError(err)
		}
		conf, err := c.ProcessReload(h.Log, Domain, configSchema)
		if err != nil {
			return err
		}
		yamlColl.LoadYAML(yamlLog, filterYAML(o, h.Log, conf))
		return nil
	})
	// A removed device tracker leaves the persons that follow it.
	if _, err := h.Bus.Listen("entity_registry_updated", func(ev *core.Event) {
		id := pyval.Str(ev.Data.Value("entity_id"))
		for _, p := range coll.Items() {
			l, _ := p.Value("device_trackers").(*pyval.List)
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
				_, _ = coll.Update(pyval.Str(p.Value("id")), pyval.DictOf("device_trackers", keep))
			}
		}
	}, func(d *pyval.Dict) bool {
		id, _ := d.Value("entity_id").(string)
		return d.Value("action") == "remove" && strings.HasPrefix(id, "device_tracker.")
	}); err != nil {
		return nil, err
	}
	if _, err := h.Bus.Listen(auth.EventUserRemoved, func(ev *core.Event) {
		uid := ev.Data.Value("user_id")
		for _, p := range coll.Items() {
			if p.Value("user_id") == uid {
				upd := pyval.DictOf("user_id", nil)
				if dt := p.Value("device_trackers"); dt != nil {
					_ = upd.Set("device_trackers", dt)
				}
				_, _ = coll.Update(pyval.Str(p.Value("id")), upd)
			}
		}
	}, nil); err != nil {
		return nil, err
	}
	return coll, nil
}

// AddUserDeviceTracker adds deviceTrackerEntityID to the stored person
// linked to userID, if one exists and does not already include it.
func AddUserDeviceTracker(coll *collection.Collection, userID, deviceTrackerEntityID string) error {
	if coll == nil || userID == "" || deviceTrackerEntityID == "" {
		return nil
	}
	for _, p := range coll.Items() {
		if p.Value("user_id") != userID {
			continue
		}
		var items []any
		if l, ok := p.Value("device_trackers").(*pyval.List); ok && l != nil {
			for _, it := range l.Items {
				if pyval.Str(it) == deviceTrackerEntityID {
					return nil
				}
				items = append(items, it)
			}
		}
		items = append(items, deviceTrackerEntityID)
		_, err := coll.Update(pyval.Str(p.Value("id")), pyval.DictOf("device_trackers", pyval.NewList(items...)))
		return err
	}
	return nil
}

// ownError is a person HomeAssistantError; without cached exception
// translations its message is the key, as in HA.
type ownError struct{ key string }

func (e *ownError) Error() string { return e.key }

func (e *ownError) Translation() *core.Translation {
	return &core.Translation{Domain: Domain, Key: e.key}
}

func registerOwnProfile(ws *wsapi.API, coll, yamlColl *collection.Collection, am *auth.Manager) {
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
			if it.Value("user_id") == u.ID {
				person = it
				break
			}
		}
		if m.Has("picture") {
			if person == nil {
				key := "no_person_linked"
				for _, it := range yamlColl.Items() {
					if it.Value("user_id") == u.ID {
						key = "person_not_editable"
					}
				}
				return &ownError{key}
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
				_ = upd.Set("device_trackers", person.Value("device_trackers"))
				p, err := coll.Update(pyval.Str(person.Value("id")), upd)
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

// SearchMembers provides entity membership lookups for search/related.
type SearchMembers struct {
	Entities *entity.Manager
}

// WithEntity returns person entity IDs that track entityID (persons_with_entity).
func (s SearchMembers) WithEntity(entityID string) []string {
	if s.Entities == nil {
		return nil
	}
	comp := s.Entities.Component(Domain)
	if comp == nil {
		return nil
	}
	var out []string
	for _, e := range comp.Entities() {
		p, ok := e.(*Person)
		if !ok {
			continue
		}
		p.mu.Lock()
		has := slices.Contains(p.trackerIDs(), entityID)
		p.mu.Unlock()
		if has {
			out = append(out, p.EntityID())
		}
	}
	return out
}

// EntitiesIn returns the device tracker entity IDs for personEntityID (entities_in_person).
func (s SearchMembers) EntitiesIn(personEntityID string) []string {
	if s.Entities == nil {
		return nil
	}
	comp := s.Entities.Component(Domain)
	if comp == nil {
		return nil
	}
	p, ok := comp.Entity(personEntityID).(*Person)
	if !ok {
		return nil
	}
	p.mu.Lock()
	ids := p.trackerIDs()
	p.mu.Unlock()
	return ids
}
