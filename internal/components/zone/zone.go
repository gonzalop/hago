// Package zone is the zone component: the home zone from the core config
// and the zones of the zone storage collection, as entities whose state
// is the number of persons in them.
package zone

import (
	"context"
	"sort"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/config"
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

var (
	latitude, longitude = schema.Latitude, schema.Longitude

	// CreateFields is CREATE_FIELDS.
	createFields = []schema.Field{
		schema.F(schema.Required("name"), schema.String),
		schema.F(schema.Required("latitude"), latitude),
		schema.F(schema.Required("longitude"), longitude),
		schema.F(schema.Default("radius", defaultRadius), schema.CoerceFloat),
		schema.F(schema.Default("passive", false), schema.Boolean),
		schema.F(schema.Optional("icon"), schema.Icon),
	}
	updateFields = []schema.Field{
		schema.F(schema.Optional("name"), schema.String),
		schema.F(schema.Optional("latitude"), latitude),
		schema.F(schema.Optional("longitude"), longitude),
		schema.F(schema.Optional("radius"), schema.CoerceFloat),
		schema.F(schema.Optional("passive"), schema.Boolean),
		schema.F(schema.Optional("icon"), schema.Icon),
	}
	createSchema = schema.NewDict(schema.PreventExtra, createFields...)
	updateSchema = schema.NewDict(schema.PreventExtra, updateFields...)

	// configSchema is CONFIG_SCHEMA: the zone section, a list of zones;
	// "zone:" alone is no zones.
	configSchema = section(schema.Any(schema.All(schema.EnsureList, schema.ListOf(createSchema.Validate)), emptyValue))
)

// emptyValue is empty_value.
func emptyValue(v any) (any, error) {
	if d, ok := v.(*pyval.Dict); ok && d.Len() == 0 {
		return pyval.NewList(), nil
	}
	return nil, schema.Errorf("Not a default value")
}

// section validates config[Domain] with v, [] when there is none.
func section(v schema.Validator) schema.Validator {
	return func(c any) (any, error) {
		sec, ok := c.(*pyval.Dict).GetStr(Domain)
		if !ok {
			return pyval.NewList(), nil
		}
		out, err := v(sec)
		if err != nil {
			return nil, schema.Prepend(err, Domain)
		}
		return out, nil
	}
}

// Check is CONFIG_SCHEMA for check_config.
func Check(cfg *config.Config) (any, error) { return configSchema(cfg.Data) }

func items(v any) []*pyval.Dict {
	l := v.(*pyval.List)
	out := make([]*pyval.Dict, len(l.Items))
	for i, x := range l.Items {
		out[i] = x.(*pyval.Dict)
	}
	return out
}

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
	track := func(set map[string]bool) func(ev *core.Event) {
		return func(ev *core.Event) {
			id := pyval.Str(get(ev.Data, "entity_id"))
			s, _ := get(ev.Data, "new_state").(*core.State)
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
		}
	}
	z.OnRemove(h.TrackDomainStates([]string{"person"}, track(z.persons)))
	z.OnRemove(h.TrackDomainStates([]string{"device_tracker"}, track(z.trackers)))
	return nil
}

func homeConfig(cfg *coreconfig.Config) *pyval.Dict {
	lat, lon, radius := cfg.HomeZone()
	return pyval.DictOf("name", cfg.LocationName(), "latitude", lat, "longitude", lon,
		"radius", radius, "icon", "mdi:home", "passive", false)
}

// Options are what Setup needs besides the hass.
type Options struct {
	Entities *entity.Manager
	Auth     *auth.Manager
	Core     *coreconfig.Config
	WS       *wsapi.API
	// YAML is configuration.yaml; Load reads it again, for reload.
	YAML *config.Config
	Load func() (*config.Config, error)
}

// Setup sets up the zone component (async_setup). It returns nil, having
// logged why, when the zone section is invalid.
func Setup(o Options) (*collection.Collection, error) {
	m, cfg := o.Entities, o.Core
	h := m.Hass()
	conf, ok := o.YAML.ProcessSetup(h.Log, Domain, configSchema)
	if !ok {
		return nil, nil
	}
	comp := m.NewComponent(Domain, 0)
	ids := &collection.IDManager{}
	yamlColl := collection.NewYAML(ids)
	collection.SyncEntities(yamlColl, m, comp, func(item *pyval.Dict) collection.Entity { return newZone(item, false) })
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
	}, ids)
	collection.SyncEntities(coll, m, comp, func(item *pyval.Dict) collection.Entity { return newZone(item, true) })
	if zones := items(conf); len(zones) > 0 {
		yamlColl.LoadIDLess(zones)
	}
	if err := coll.Load(); err != nil {
		return nil, err
	}
	coll.Register(o.WS, collection.WS{Prefix: Domain, Model: Domain, CreateFields: createFields, UpdateFields: updateFields})
	// _async_reload_service: the YAML zones are set up again.
	o.Auth.RegisterAdminService(Domain, "reload", nil, func(*core.ServiceCall) error {
		c, err := o.Load()
		if err != nil {
			return config.LoadError(err)
		}
		conf, err := c.ProcessReload(h.Log, Domain, configSchema)
		if err != nil {
			return err
		}
		yamlColl.LoadIDLess(items(conf))
		return nil
	})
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
