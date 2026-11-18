// Package zone is the zone component: the home zone from the core config
// and the zones of the zone storage collection, as entities whose state
// is the number of persons in them.
package zone

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "zone"

// HomeEntityID is ENTITY_ID_HOME.
const HomeEntityID = "zone.home"

const defaultRadius = 100.0

// attrInZones is device_tracker's ATTR_IN_ZONES.
const attrInZones = "in_zones"

func coord(name string, lo, hi float64) schema.Validator {
	return func(v any) (any, error) {
		f, err := schema.CoerceFloat(v)
		if err != nil || f.(float64) < lo || f.(float64) > hi {
			return nil, schema.Errorf("invalid " + name)
		}
		return f, nil
	}
}

// icon is cv.icon.
func icon(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(s.(string), ":") {
		return nil, schema.Errorf(`Icons should be specified in the form "prefix:name"`)
	}
	return s, nil
}

var (
	latitude  = coord("latitude", -90, 90)
	longitude = coord("longitude", -180, 180)

	// CreateFields is CREATE_FIELDS.
	createFields = []schema.Field{
		schema.F(schema.Required("name"), schema.String),
		schema.F(schema.Required("latitude"), latitude),
		schema.F(schema.Required("longitude"), longitude),
		schema.F(schema.Default("radius", defaultRadius), schema.CoerceFloat),
		schema.F(schema.Default("passive", false), schema.Boolean),
		schema.F(schema.Optional("icon"), icon),
	}
	updateFields = []schema.Field{
		schema.F(schema.Optional("name"), schema.String),
		schema.F(schema.Optional("latitude"), latitude),
		schema.F(schema.Optional("longitude"), longitude),
		schema.F(schema.Optional("radius"), schema.CoerceFloat),
		schema.F(schema.Optional("passive"), schema.Boolean),
		schema.F(schema.Optional("icon"), icon),
	}
	createSchema = schema.NewDict(schema.PreventExtra, createFields...)
	updateSchema = schema.NewDict(schema.PreventExtra, updateFields...)
)

// Zone is a zone entity.
type Zone struct {
	entity.Base
	editable bool

	mu       sync.Mutex
	config   *pyval.Dict
	persons  map[string]bool
	trackers map[string]bool
}

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

func newZone(config *pyval.Dict, editable bool) *Zone {
	z := &Zone{editable: editable, persons: map[string]bool{}, trackers: map[string]bool{}}
	z.applyConfig(config)
	return z
}

// applyConfig is _set_attrs_from_config + _generate_attrs; it runs under
// the entity's attribute lock once the entity is added.
func (z *Zone) applyConfig(config *pyval.Dict) {
	z.config = config
	name := pyval.Str(get(config, "name"))
	z.Attr.Name = entity.Set(&name)
	z.Attr.ShouldPoll = entity.Set(false)
	if id, ok := config.GetStr("id"); ok {
		s := pyval.Str(id)
		z.Attr.UniqueID = &s
	}
	if ic, ok := config.GetStr("icon"); ok && ic != nil {
		s := pyval.Str(ic)
		z.Attr.Icon = entity.Set(&s)
	} else {
		z.Attr.Icon = entity.Set[*string](nil)
	}
	z.generateAttrs()
}

func sortedKeys(m map[string]bool) *pyval.List {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	l := pyval.NewList()
	for _, k := range keys {
		l.Items = append(l.Items, k)
	}
	return l
}

func (z *Zone) generateAttrs() {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf(
		"latitude", get(z.config, "latitude"), "longitude", get(z.config, "longitude"),
		"radius", get(z.config, "radius"), "passive", get(z.config, "passive"),
		"persons", sortedKeys(z.persons), "device_trackers", sortedKeys(z.trackers), "editable", z.editable,
	))
}

// State is the number of persons in the zone.
func (z *Zone) State() any {
	z.mu.Lock()
	defer z.mu.Unlock()
	return int64(len(z.persons))
}

// UpdateConfig is async_update_config.
func (z *Zone) UpdateConfig(config *pyval.Dict) {
	if pyval.Equal(z.config, config) {
		return
	}
	entity.Apply(z, func() { z.applyConfig(config) })
}

// inZone is _state_is_in_zone.
func (z *Zone) inZone(s *core.State) bool {
	if s == nil {
		return false
	}
	v, ok := s.Attributes.GetStr(attrInZones)
	if !ok {
		return false
	}
	ok, _ = pyval.Contains(v, z.EntityID())
	return ok
}

// AddedToHass tracks persons and device trackers in the zone.
func (z *Zone) AddedToHass(context.Context) error {
	h := z.Hass()
	z.mu.Lock()
	for _, s := range h.States.All("person") {
		if z.inZone(s) {
			z.persons[s.EntityID] = true
		}
	}
	for _, s := range h.States.All("device_tracker") {
		if z.inZone(s) {
			z.trackers[s.EntityID] = true
		}
	}
	z.mu.Unlock()
	entity.Apply(z, z.generateAttrs)
	unsub, err := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		eid, _ := ev.Data.GetStr("entity_id")
		id, _ := eid.(string)
		domain, _, _ := strings.Cut(id, ".")
		var set map[string]bool
		switch domain {
		case "person":
			set = z.persons
		case "device_tracker":
			set = z.trackers
		default:
			return
		}
		ns, _ := ev.Data.GetStr("new_state")
		s, _ := ns.(*core.State)
		z.mu.Lock()
		before := len(set)
		if z.inZone(s) {
			set[id] = true
		} else {
			delete(set, id)
		}
		changed := len(set) != before
		z.mu.Unlock()
		if changed {
			entity.Apply(z, z.generateAttrs)
		}
	}, nil)
	if err != nil {
		return err
	}
	z.OnRemove(unsub)
	return nil
}

func homeConfig(cfg *coreconfig.Config) *pyval.Dict {
	lat, lon := cfg.Location()
	return pyval.DictOf("name", cfg.LocationName(), "latitude", lat, "longitude", lon,
		"radius", cfg.Radius(), "icon", "mdi:home", "passive", false)
}

// Setup sets up the zone component (async_setup).
//
// shortcut: zones from configuration.yaml and the reload service arrive
// with the YAML loader (stage 3).
func Setup(h *core.Hass, m *entity.Manager, cfg *coreconfig.Config, ws *wsapi.API) (*collection.Collection, error) {
	comp := m.NewComponent(Domain, 0)
	coll := collection.New(storage.New(h, 1, 1, Domain, storage.Options{}), collection.Hooks{
		Create: func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := createSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		SuggestedID: func(d *pyval.Dict) string { return pyval.Str(get(d, "name")) },
		Update: func(item, d *pyval.Dict) (*pyval.Dict, error) {
			v, err := updateSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			out := item.Copy()
			upd := v.(*pyval.Dict)
			for i := range upd.Len() {
				k, val := upd.At(i)
				_ = out.Set(k, val)
			}
			return out, nil
		},
	}, nil)
	collection.SyncEntities(coll, m, comp, func(item *pyval.Dict) collection.Entity { return newZone(item, true) })
	if err := coll.Load(); err != nil {
		return nil, err
	}
	coll.Register(ws, collection.WS{Prefix: Domain, Model: Domain, CreateFields: createFields, UpdateFields: updateFields})
	if comp.Entity(HomeEntityID) != nil {
		return coll, nil
	}
	home := newZone(homeConfig(cfg), true)
	home.SetEntityID(HomeEntityID)
	if err := comp.AddEntities(context.Background(), []entity.Entity{home}, false); err != nil {
		return nil, err
	}
	if _, err := h.Bus.Listen(core.EventCoreConfigUpdate, func(*core.Event) { home.UpdateConfig(homeConfig(cfg)) }, nil); err != nil {
		return nil, err
	}
	return coll, nil
}
