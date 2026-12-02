// Package group is the group integration: old-style groups (group.*
// entities whose state summarises their members, from configuration.yaml
// or made by the set and remove services) and helper groups (config
// entries of one entity domain, helpers.go: binary_sensor, button, cover,
// light, sensor and switch groups).
package group

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
)

// Domain is the integration's domain.
const Domain = "group"

const (
	stateOn  = "on"
	stateOff = "off"
)

// singleStateType is SingleStateType.
type singleStateType struct{ on, off string }

// excludedDomains is EXCLUDED_DOMAINS: members tracked but not watched.
var excludedDomains = map[string]bool{"air_quality": true, "sensor": true, "weather": true}

// onOffStates is ON_OFF_STATES: a domain's on states, default on state
// and off state.
var onOffStates = []struct {
	domain   string
	on       []string
	def, off string
}{
	{"alarm_control_panel", []string{"on", "armed_away", "armed_custom_bypass", "armed_home", "armed_night",
		"armed_vacation", "triggered"}, "on", "off"},
	{"climate", []string{"on", "heat", "cool", "heat_cool", "auto", "fan_only"}, "on", "off"},
	{"cover", []string{"open"}, "open", "closed"},
	{"device_tracker", []string{"home"}, "home", "not_home"},
	{"lock", []string{"locking", "open", "opening", "unlocked", "unlocking"}, "unlocked", "locked"},
	{"media_player", []string{"on", "paused", "playing", "idle"}, "on", "off"},
	{"person", []string{"home"}, "home", "not_home"},
	{"plant", []string{"problem"}, "problem", "ok"},
	{"vacuum", []string{"on", "cleaning", "returning", "error"}, "on", "off"},
	{"water_heater", []string{"on", "eco", "electric", "performance", "high_demand", "heat_pump", "gas"}, "on", "off"},
}

// registry is GroupIntegrationRegistry.
type registry struct {
	onOff       map[string]string // on state -> off state
	offOn       map[string]string // off state -> default on state
	onByDomain  map[string]map[string]bool
	mu          sync.Mutex
	stateGroups map[string]singleStateType // by domain and by group entity id
}

func newRegistry() *registry {
	r := &registry{onOff: map[string]string{stateOn: stateOff}, offOn: map[string]string{stateOff: stateOn},
		onByDomain: map[string]map[string]bool{}, stateGroups: map[string]singleStateType{}}
	for _, d := range onOffStates {
		set := map[string]bool{}
		for _, s := range d.on {
			if _, ok := r.onOff[s]; !ok {
				r.onOff[s] = d.off
			}
			set[s] = true
		}
		if _, ok := r.offOn[d.off]; !ok {
			r.offOn[d.off] = d.def
		}
		r.stateGroups[d.domain] = singleStateType{d.def, d.off}
		r.onByDomain[d.domain] = set
	}
	return r
}

// Groups is the set-up integration.
type Groups struct {
	m     *entity.Manager
	comp  *entity.Component
	reg   *registry
	mu    sync.Mutex // the service lock
	order int64      // GROUP_ORDER
	load  func() (*config.Config, error)
}

// Group is an old-style group entity. Its fields are guarded by the
// attribute lock.
type Group struct {
	entity.Base
	g                *Groups
	members          []string // _entity_ids
	tracking         []string
	trackable        []string
	single           *singleStateType
	all              bool // mode: all instead of any
	order            int64
	createdByService bool
	state            *string
	onOff            map[string]bool
	assumed          map[string]bool
	onStates         map[string]bool
	assumedState     bool
	unsub            func()
}

// Setup is async_setup: the groups in cfg, then the services. load
// reads configuration.yaml again for reload. It returns nil, having
// logged why, when the config is invalid.
func Setup(ctx context.Context, m *entity.Manager, cfg *config.Config, load func() (*config.Config, error)) (*Groups, error) {
	conf, ok := cfg.ProcessSetup(m.Hass().Log, Domain, configSchema)
	if !ok {
		return nil, nil
	}
	g := &Groups{m: m, comp: m.NewComponent(Domain, 0), reg: newRegistry(), load: load}
	if err := g.processConfig(ctx, conf.(*pyval.Dict)); err != nil {
		return nil, err
	}
	g.registerServices()
	return g, nil
}

// Check is CONFIG_SCHEMA for check_config: the validated group section,
// nil when there is none.
func Check(cfg *config.Config) (any, error) {
	if _, ok := cfg.Data.GetStr(Domain); !ok {
		return nil, nil
	}
	return configSchema(cfg.Data)
}

// confPreprocess is _conf_preprocess.
func confPreprocess(v any) (any, error) {
	if _, ok := v.(*pyval.Dict); !ok {
		return pyval.DictOf("entities", v), nil
	}
	return v, nil
}

// configSchema is CONFIG_SCHEMA.
var configSchema = func() schema.Validator {
	f, opt := schema.F, schema.Optional
	group := schema.All(confPreprocess, schema.NewDict(schema.PreventExtra,
		f(opt("entities"), schema.Any(entity.EntityIDs, schema.Literal(nil))),
		f(opt("name"), schema.String),
		f(opt("icon"), schema.Icon),
		f(opt("all"), schema.Boolean)).Validate)
	section := func(v any) (any, error) { // {cv.match_all: group}
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a mapping")
		}
		out := pyval.NewDict()
		var errs []*schema.Invalid
		for i := range d.Len() {
			k, x := d.At(i)
			nx, err := group(x)
			if err != nil {
				errs = append(errs, schema.Prepend(err, k).Leaves()...)
				continue
			}
			_ = out.Set(k, nx)
		}
		if errs != nil {
			return nil, schema.Multiple(errs)
		}
		return out, nil
	}
	return func(v any) (any, error) {
		d := v.(*pyval.Dict)
		sec, ok := d.GetStr(Domain)
		if !ok {
			return pyval.NewDict(), nil
		}
		out, err := section(sec)
		if err != nil {
			return nil, schema.Prepend(err, Domain)
		}
		return out, nil
	}
}()

// processConfig is async_process_config: the groups of the validated
// group: section.
func (g *Groups) processConfig(ctx context.Context, conf *pyval.Dict) error {
	var entities []entity.Entity
	for i := range conf.Len() {
		k, v := conf.At(i)
		c := v.(*pyval.Dict)
		objectID := pyval.Str(k)
		name := objectID
		if n, ok := c.GetStr("name"); ok {
			name = n.(string)
		}
		ids, _ := c.GetStr("entities")
		var icon *string
		if v, ok := c.GetStr("icon"); ok {
			s := v.(string)
			icon = &s
		}
		all, _ := c.GetStr("all")
		entities = append(entities, g.newGroup(name, pyval.Strings(ids), icon, all == true, objectID, false))
	}
	if len(entities) == 0 {
		return nil
	}
	return g.comp.AddEntities(ctx, entities, false)
}

// reload is _async_reload_service: the groups not made by services are
// set up again from configuration.yaml.
func (g *Groups) reload(ctx context.Context) error {
	cfg, err := g.load()
	if err != nil {
		g.m.Hass().Log.Error(err.Error())
		return nil
	}
	conf, ok := cfg.Process(g.m.Hass().Log, Domain, configSchema)
	if !ok {
		return nil
	}
	for _, e := range g.comp.Entities() {
		if grp, ok := e.(*Group); ok && !grp.createdByService {
			g.comp.RemoveEntity(ctx, grp.EntityID())
		}
	}
	return g.processConfig(ctx, conf.(*pyval.Dict))
}

// State implements entity.Entity.
func (e *Group) State() any {
	if e.state == nil {
		return nil
	}
	return *e.state
}

// AssumedState implements entity.Entity.
func (e *Group) AssumedState() bool { return e.assumedState }

// ExtraStateAttributes implements entity.Entity.
func (e *Group) ExtraStateAttributes() *pyval.Dict {
	ids := make([]any, len(e.tracking))
	for i, id := range e.tracking {
		ids[i] = id
	}
	d := pyval.DictOf("entity_id", pyval.Tuple(ids), "order", e.order)
	if e.createdByService {
		_ = d.Set("auto", true)
	}
	return d
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Group) UnrecordedAttributes() []string { return []string{"entity_id", "order", "auto"} }

// AddedToHass implements entity.AddedToHass.
func (e *Group) AddedToHass(context.Context) error {
	e.Mutate(func() { e.setTracked(e.members) })
	h := e.Hass()
	if h.State() == core.StateRunning {
		e.start()
	} else {
		unsub := h.Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) { e.start() })
		e.OnRemove(unsub)
	}
	e.OnRemove(e.deregister)
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (e *Group) WillRemoveFromHass(context.Context) { e.Mutate(e.stopTracking) }

func (e *Group) deregister() {
	e.g.reg.mu.Lock()
	delete(e.g.reg.stateGroups, e.EntityID())
	e.g.reg.mu.Unlock()
}

// setTracked is _set_tracked. Call it with the attribute lock held.
func (e *Group) setTracked(ids []string) {
	e.tracking, e.trackable, e.single = nil, nil, nil
	if len(ids) == 0 {
		return
	}
	r := e.g.reg
	r.mu.Lock()
	defer r.mu.Unlock()
	types := map[singleStateType]bool{}
	for _, id := range ids {
		lower := strings.ToLower(id)
		domain, _, _ := strings.Cut(lower, ".")
		e.tracking = append(e.tracking, lower)
		if !excludedDomains[domain] {
			e.trackable = append(e.trackable, lower)
		}
		if t, ok := r.stateGroups[domain]; ok {
			types[t] = true
		} else if domain == Domain {
			// A group of a group with a single state type.
			if t, ok := r.stateGroups[id]; ok {
				types[t] = true
			}
		} else {
			types[singleStateType{stateOn, stateOff}] = true
		}
	}
	if len(types) == 1 {
		for t := range types {
			e.single = &t
		}
		r.stateGroups[e.EntityID()] = *e.single
	}
}

// updateTracked is async_update_tracked_entity_ids.
func (e *Group) updateTracked(ids []string) {
	e.Mutate(func() {
		e.stopTracking()
		e.setTracked(ids)
		e.resetTracked()
	})
	e.start()
}

// start is _async_start: track the members and write the state.
func (e *Group) start() {
	e.Mutate(func() {
		e.resetTracked()
		if len(e.trackable) > 0 && e.unsub == nil {
			e.unsub = e.Hass().TrackStateChangeEvent(e.trackable, e.memberChanged)
		}
		e.updateState(nil)
	})
	entity.WriteState(e)
}

// stopTracking is _async_stop. Call it with the attribute lock held.
func (e *Group) stopTracking() {
	if e.unsub != nil {
		e.unsub()
		e.unsub = nil
	}
}

// memberChanged is _async_state_changed_listener.
func (e *Group) memberChanged(ev *core.Event) {
	stopped := false
	e.Mutate(func() {
		if e.unsub == nil {
			stopped = true
			return
		}
		ns, _ := ev.Data.GetStr("new_state")
		st, _ := ns.(*core.State)
		if st == nil {
			e.resetTracked()
			e.updateState(nil)
		} else {
			e.updateState(st)
		}
	})
	if stopped {
		return
	}
	e.SetContext(ev.Context)
	entity.WriteState(e)
}

// resetTracked is _reset_tracked_state. Call it with the attribute lock
// held.
func (e *Group) resetTracked() {
	e.onOff, e.assumed, e.onStates = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, id := range e.trackable {
		if st := e.Hass().States.Get(id); st != nil {
			e.see(st)
		}
	}
}

func assumedAttr(st *core.State) bool {
	v, _ := st.Attributes.GetStr("assumed_state")
	return pyval.Truthy(v)
}

// see is _see_state. Call it with the attribute lock held.
func (e *Group) see(st *core.State) {
	r := e.g.reg
	domain, _, _ := strings.Cut(st.EntityID, ".")
	e.assumed[st.EntityID] = assumedAttr(st)
	on, ok := r.onByDomain[domain]
	if !ok { // a group of a group
		if _, ok := r.onOff[st.State]; ok {
			e.onStates[st.State] = true
		} else if s, ok := r.offOn[st.State]; ok {
			e.onStates[s] = true
		}
		_, e.onOff[st.EntityID] = r.onOff[st.State]
		return
	}
	for s := range on {
		e.onStates[s] = true
	}
	e.onOff[st.EntityID] = on[st.State]
}

func (e *Group) mode(m map[string]bool) bool {
	if e.all {
		for _, v := range m {
			if !v {
				return false
			}
		}
		return true
	}
	for _, v := range m {
		if v {
			return true
		}
	}
	return false
}

// updateState is _async_update_group_state; changed is the only member
// state changed since the last update, if known. Call it with the
// attribute lock held.
func (e *Group) updateState(changed *core.State) {
	if changed != nil {
		e.see(changed)
	}
	if len(e.onOff) == 0 {
		return
	}
	if changed == nil || (e.assumedState && !assumedAttr(changed)) {
		e.assumedState = e.mode(e.assumed)
	} else if assumedAttr(changed) {
		e.assumedState = true
	}
	if len(e.onStates) == 0 {
		e.state = nil
		return
	}
	// HA picks the single on state here too, then always overwrites it.
	onState := stateOn
	if e.single != nil {
		onState = e.single.on
	}
	state := stateOff
	switch {
	case e.mode(e.onOff):
		state = onState
	case e.single != nil:
		state = e.single.off
	}
	e.state = &state
}

// generateEntityID is async_generate_entity_id for group.{}.
func (g *Groups) generateEntityID(name string) string {
	if name == "" {
		name = "Unnamed Device"
	}
	preferred := Domain + "." + slug.Slugify(strings.ToLower(name), "_")
	id := preferred
	for tries := 2; !g.m.Hass().States.Available(id); tries++ {
		id = fmt.Sprintf("%s_%d", preferred, tries)
	}
	return id
}

// newGroup is Group.async_create_group_entity.
func (g *Groups) newGroup(name string, ids []string, icon *string, all bool, objectID string, byService bool) *Group {
	e := &Group{g: g, members: ids, all: all, order: g.order, createdByService: byService}
	g.order++
	e.Attr.Name = entity.Set(&name)
	e.Attr.Icon = entity.Set(icon)
	e.Attr.ShouldPoll = entity.Set(false)
	e.SetEntityID(g.generateEntityID(objectID))
	return e
}

// create is Group.async_create_group for a service-made group.
func (g *Groups) create(ctx context.Context, name string, ids []string, icon *string, all bool, objectID string,
	cctx *core.Context) error {
	e := g.newGroup(name, ids, icon, all, objectID, true)
	if cctx != nil {
		e.SetContext(cctx)
	}
	return g.comp.AddEntities(ctx, []entity.Entity{e}, false)
}

func (g *Groups) registerServices() {
	h := g.m.Hass()
	f, opt, ex := schema.F, schema.Optional, schema.Exclusive
	setSchema := schema.NewDict(schema.PreventExtra,
		f(schema.Required("object_id"), schema.Slug),
		f(opt("name"), schema.String),
		f(opt("icon"), schema.String),
		f(opt("all"), schema.Boolean),
		f(ex("entities", "entities"), entity.EntityIDs),
		f(ex("add_entities", "entities"), entity.EntityIDs),
		f(ex("remove_entities", "entities"), entity.EntityIDs))
	removeSchema := schema.NewDict(schema.PreventExtra, f(schema.Required("object_id"), schema.Slug))
	reg := func(service string, d *schema.Dict, fn func(context.Context, *core.ServiceCall) error) {
		h.Services.Register(Domain, service, &core.Service{
			Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
				if data == nil {
					data = pyval.NewDict()
				}
				v, err := d.Validate(data)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) { return nil, fn(ctx, call) }})
	}
	reg("reload", schema.NewDict(schema.PreventExtra), func(ctx context.Context, _ *core.ServiceCall) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.reload(ctx)
	})
	reg("set", setSchema, func(ctx context.Context, call *core.ServiceCall) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.groupsService(ctx, call)
	})
	reg("remove", removeSchema, func(ctx context.Context, call *core.ServiceCall) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.groupsService(ctx, call)
	})
}

// groupsService is _async_groups_service.
func (g *Groups) groupsService(ctx context.Context, call *core.ServiceCall) error {
	d := call.Data
	get := func(k string) (any, bool) { return d.GetStr(k) }
	oid, _ := get("object_id")
	objectID := oid.(string)
	entityID := Domain + "." + objectID
	e, _ := g.comp.Entity(entityID).(*Group)

	if call.Service == "set" && e == nil {
		var ids []string
		if v, _ := get("entities"); len(pyval.Strings(v)) > 0 {
			ids = pyval.Strings(v)
		} else if v, _ := get("add_entities"); len(pyval.Strings(v)) > 0 {
			ids = pyval.Strings(v)
		}
		name := objectID
		if v, ok := get("name"); ok {
			name = v.(string)
		}
		var icon *string
		if v, ok := get("icon"); ok {
			s := v.(string)
			icon = &s
		}
		all, _ := get("all")
		return g.create(ctx, name, ids, icon, all == true, objectID, call.Context)
	}
	if e == nil {
		g.m.Hass().Log.Warn(fmt.Sprintf("%s:Group '%s' doesn't exist!", call.Service, objectID))
		return nil
	}
	e.SetContext(call.Context)

	if call.Service == "remove" {
		g.comp.RemoveEntity(ctx, entityID)
		return nil
	}
	tracking := func() []string {
		var t []string
		e.Mutate(func() { t = slices.Clone(e.tracking) })
		return t
	}
	if v, ok := get("add_entities"); ok {
		e.updateTracked(union(tracking(), pyval.Strings(v)))
	}
	if v, ok := get("remove_entities"); ok {
		drop := pyval.Strings(v)
		e.updateTracked(slices.DeleteFunc(tracking(), func(id string) bool { return slices.Contains(drop, id) }))
	}
	if v, ok := get("entities"); ok {
		e.updateTracked(pyval.Strings(v))
	}
	needUpdate := false
	e.Mutate(func() {
		if v, ok := get("name"); ok {
			s := v.(string)
			e.Attr.Name = entity.Set(&s)
			needUpdate = true
		}
		if v, ok := get("icon"); ok {
			s := v.(string)
			e.Attr.Icon = entity.Set(&s)
			needUpdate = true
		}
		if v, ok := get("all"); ok {
			e.all = v == true
			needUpdate = true
		}
	})
	if needUpdate {
		entity.WriteState(e)
	}
	return nil
}

// union is set(a) | set(b).
//
// shortcut: HA builds a Python set of strings, whose order follows string
// hashes; this keeps a's order and appends b's new ids.
func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, id := range b {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// WithEntity returns group entity IDs that contain entityID (groups_with_entity).
func (g *Groups) WithEntity(entityID string) []string {
	if g == nil || g.comp == nil {
		return nil
	}
	var out []string
	for _, e := range g.comp.Entities() {
		gr, ok := e.(*Group)
		if !ok {
			continue
		}
		var has bool
		gr.Mutate(func() { has = slices.Contains(gr.tracking, entityID) })
		if has {
			out = append(out, gr.EntityID())
		}
	}
	return out
}

// EntitiesIn returns the member entity IDs of groupEntityID (group.get_entity_ids).
func (g *Groups) EntitiesIn(groupEntityID string) []string {
	if g == nil || g.comp == nil {
		return nil
	}
	gr, ok := g.comp.Entity(groupEntityID).(*Group)
	if !ok {
		return nil
	}
	var out []string
	gr.Mutate(func() { out = slices.Clone(gr.tracking) })
	return out
}
