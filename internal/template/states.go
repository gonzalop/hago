package template

import (
	"fmt"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

// StateReader is the state machine as the state functions read it;
// *core.StateMachine implements it.
type StateReader interface {
	Get(entityID string) *core.State
	All(domains ...string) []*core.State
	Count(domains ...string) int
}

// Hass is the hass instance behind the functions that need one.
type Hass struct {
	States StateReader
	// Location is the home's latitude and longitude.
	Location func() (lat, lon float64)
	// Units is the configured unit system.
	Units func() *units.System
	// EntityOptions returns the entity registry options of an entity,
	// nil when it is not registered.
	EntityOptions func(entityID string) *pyval.Dict
	// EntityDomain returns the integration that added a platform entity
	// (entity_sources), "" when unknown.
	EntityDomain func(entityID string) string
	// IntegrationEntities returns the entities an integration added, in
	// entity_sources order.
	IntegrationEntities func(domain string) []string
	// Registries are the area, floor, label, device, entity and issue
	// registries; nil leaves the registry functions out.
	Registries *registry.Registries
	// ConfigEntries returns the config entries; nil when there are none.
	ConfigEntries func() []ConfigEntry
}

const statesModule = "homeassistant.helpers.template.states"

var _ StateReader = (*core.StateMachine)(nil)

// hostBinder is a global that is bound to the renderer on first use, like
// HostFunc, so it can record what the render reads.
type hostBinder interface{ bind(r *Renderer) any }

// lookuper is a host object whose attribute and item lookups are the same
// and can fail (AllStates and DomainStates raise TemplateError for invalid
// ids).
type lookuper interface{ lookup(key any) (any, error) }

// templateError is a homeassistant.exceptions.TemplateError raised inside a
// render.
func templateError(format string, args ...any) error {
	return pyval.Errorf("TemplateError", format, args...)
}

// reservedStateNames are attributes Jinja probes on globals (_RESERVED_NAMES).
var reservedStateNames = map[string]bool{"contextfunction": true, "evalcontextfunction": true,
	"environmentfunction": true, "jinja_pass_arg": true}

type allStatesGlobal struct{ h *Hass }

func (g allStatesGlobal) bind(r *Renderer) any { return &allStates{r: r, h: g.h} }

// allStates is AllStates: the states global.
type allStates struct {
	r *Renderer
	h *Hass
}

func (*allStates) PyType() string   { return "AllStates" }
func (*allStates) PyModule() string { return statesModule }
func (*allStates) PyRepr() string   { return "<template AllStates>" }

func (s *allStates) lookup(key any) (any, error) {
	name, ok := key.(string)
	if !ok {
		return nil, pyval.TypeError("argument of type '%s' is not a container or iterable", pyval.QualName(key))
	}
	if strings.Contains(name, ".") {
		return s.r.stateIfValid(s.h, name)
	}
	if reservedStateNames[name] {
		return nil, nil
	}
	if !core.ValidDomain(name) {
		return nil, templateError("Invalid domain name '%s'", name)
	}
	return &domainStates{r: s.r, h: s.h, domain: name}, nil
}

// PyIter implements pyval.Iterable.
func (s *allStates) PyIter(yield func(any) bool) error {
	s.r.collectAll(false)
	for _, st := range s.h.States.All() {
		if !yield(&templateState{r: s.r, h: s.h, st: st}) {
			break
		}
	}
	return nil
}

// PyLen implements pyval.Lener.
func (s *allStates) PyLen() int {
	s.r.collectAll(true)
	return s.h.States.Count()
}

// PyCall is states(entity_id, rounded, with_unit).
func (s *allStates) PyCall(args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("states", args, kwargs, []string{"entity_id", "rounded", "with_unit"}, pyval.Required, missing, false)
	if err != nil {
		return nil, err
	}
	id, err := entityIDArg(a[0])
	if err != nil {
		return nil, err
	}
	st := s.r.state(s.h, id)
	if st == nil {
		return core.StateUnknown, nil
	}
	rounded := a[1]
	if rounded == missing {
		rounded = a[2]
	}
	if pyval.Truthy(rounded) || pyval.Truthy(a[2]) {
		return st.formatState(pyval.Truthy(rounded), pyval.Truthy(a[2])), nil
	}
	st.touch()
	return st.st.State, nil
}

// domainStates is DomainStates: states.<domain>.
type domainStates struct {
	r      *Renderer
	h      *Hass
	domain string
}

func (*domainStates) PyType() string   { return "DomainStates" }
func (*domainStates) PyModule() string { return statesModule }
func (d *domainStates) PyRepr() string { return fmt.Sprintf("<template DomainStates('%s')>", d.domain) }
func (d *domainStates) lookup(key any) (any, error) {
	return d.r.stateIfValid(d.h, d.domain+"."+pyval.Str(key))
}

// PyIter implements pyval.Iterable.
func (d *domainStates) PyIter(yield func(any) bool) error {
	d.r.collectDomain(d.domain, false)
	for _, st := range d.h.States.All(d.domain) {
		if !yield(&templateState{r: d.r, h: d.h, st: st}) {
			break
		}
	}
	return nil
}

// PyLen implements pyval.Lener.
func (d *domainStates) PyLen() int {
	d.r.collectDomain(d.domain, true)
	return d.h.States.Count(d.domain)
}

// templateState is TemplateState: a state that records the entity in the
// render info when its properties are read. States yielded by iterating
// states do not (the iteration already recorded the domain).
type templateState struct {
	r       *Renderer
	h       *Hass
	st      *core.State
	collect bool
	fromID  bool // TemplateStateFromEntityId
}

func (*templateState) PyType() string   { return "TemplateState" }
func (*templateState) PyModule() string { return statesModule }

func (t *templateState) PyRepr() string {
	if t.fromID {
		return "<template TemplateStateFromEntityId(" + t.st.EntityID + ")>"
	}
	return "<template TemplateState(" + t.stateRepr() + ")>"
}

func (t *templateState) PyStr() string { return t.PyRepr() }

// stateRepr is State.__repr__.
func (t *templateState) stateRepr() string {
	attrs := ""
	if t.st.Attributes.Len() > 0 {
		attrs = "; " + reprHelper(t.r, t.st.Attributes)
	}
	return fmt.Sprintf("<state %s=%s%s @ %s>", t.st.EntityID, t.st.State, attrs, t.r.env.asLocal(pyval.FromInstant(t.st.LastChanged, pyval.UTC)).IsoFormat("T"))
}

// reprHelper is homeassistant.util.repr_helper.
func reprHelper(r *Renderer, v any) string {
	switch v := v.(type) {
	case *pyval.Dict:
		parts := make([]string, v.Len())
		for i := range v.Len() {
			k, item := v.At(i)
			parts[i] = reprHelper(r, k) + "=" + reprHelper(r, item)
		}
		return strings.Join(parts, ", ")
	case pyval.DateTime:
		return r.env.asLocal(v).IsoFormat("T")
	}
	return pyval.Str(v)
}

func (t *templateState) touch() {
	if t.collect {
		t.r.collectEntity(t.st.EntityID)
	}
}

func utc(tm time.Time) pyval.DateTime { return pyval.FromInstant(tm, pyval.UTC) }

// property returns the State property name, recording the entity.
func (t *templateState) property(name string) (any, bool) {
	var v any
	switch name {
	case "state":
		v = t.st.State
	case "attributes":
		v = t.st.Attributes
	case "last_changed":
		v = utc(t.st.LastChanged)
	case "last_updated":
		v = utc(t.st.LastUpdated)
	case "last_reported":
		v = utc(t.st.LastReported())
	case "last_changed_timestamp":
		v = utc(t.st.LastChanged).Timestamp()
	case "last_reported_timestamp":
		v = utc(t.st.LastReported()).Timestamp()
	case "context":
		v = &stateContext{t.st.Context}
	case "domain":
		v = t.st.Domain
	case "object_id":
		v = t.st.ObjectID
	case "name":
		v = t.st.Name()
	default:
		return nil, false
	}
	t.touch()
	return v, true
}

// collectable are the properties __getitem__ serves
// (_COLLECTABLE_STATE_ATTRIBUTES).
var collectable = map[string]bool{"state": true, "attributes": true, "last_changed": true, "last_updated": true,
	"context": true, "domain": true, "object_id": true, "name": true}

// PyGetItem implements pyval.Itemer.
func (t *templateState) PyGetItem(key any) (any, error) {
	name, _ := key.(string)
	switch {
	case collectable[name]:
		v, _ := t.property(name)
		return v, nil
	case name == "entity_id":
		return t.st.EntityID, nil
	case name == "state_with_unit":
		return t.formatState(true, true), nil
	}
	return nil, pyval.Errorf("KeyError", "")
}

// PyGetAttr implements pyval.Attrer.
func (t *templateState) PyGetAttr(name string) (any, bool) {
	if v, ok := t.property(name); ok {
		return v, true
	}
	switch name {
	case "entity_id":
		return t.st.EntityID, true
	case "state_with_unit":
		return t.formatState(true, true), true
	case "format_state":
		return &pyval.Func{Name: "format_state", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind("format_state", args, kwargs, []string{"rounded", "with_unit"}, pyval.Required, pyval.Required)
			if err != nil {
				return nil, err
			}
			return t.formatState(pyval.Truthy(a[0]), pyval.Truthy(a[1])), nil
		}}, true
	case "as_dict":
		return &pyval.Func{Name: "as_dict", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
			if _, err := bind("as_dict", args, kwargs, nil); err != nil {
				return nil, err
			}
			return t.st.AsDict(), nil
		}}, true
	}
	return nil, false
}

// PyEqual implements pyval.Equaler: states are equal only to themselves.
func (t *templateState) PyEqual(other any) (eq, ok bool) {
	t.touch()
	o, isState := other.(*templateState)
	return isState && o.st == t.st, true
}

// PyHash implements pyval.Hasher.
func (t *templateState) PyHash() (any, error) { return t.st, nil }

// formatState is TemplateStateBase.format_state.
func (t *templateState) formatState(rounded, withUnit bool) string {
	t.touch()
	state := t.st.State
	if rounded && t.st.Domain == "sensor" {
		state = t.roundedState()
	}
	if withUnit {
		if unit, ok := t.st.Attributes.GetStr("unit_of_measurement"); ok && pyval.Truthy(unit) {
			return state + " " + pyval.Str(unit)
		}
	}
	return state
}

// roundedState is sensor.async_rounded_state.
func (t *templateState) roundedState() string {
	if t.h.EntityOptions == nil {
		return t.st.State
	}
	entry := t.h.EntityOptions(t.st.EntityID)
	if entry == nil {
		return t.st.State
	}
	opts, _ := entry.GetStr("sensor")
	so, ok := opts.(*pyval.Dict)
	if !ok || so.Len() == 0 {
		return t.st.State
	}
	precision, _ := so.GetStr("display_precision")
	if precision == nil {
		precision, _ = so.GetStr("suggested_display_precision")
	}
	if precision == nil {
		return t.st.State
	}
	f, err := pyval.ParseFloat(t.st.State)
	if err != nil {
		return t.st.State
	}
	s, err := pyval.Format(f, "z."+pyval.Str(precision)+"f")
	if err != nil {
		return t.st.State
	}
	return s
}

// stateContext is a homeassistant.core.Context read from a template.
type stateContext struct{ c *core.Context }

func (*stateContext) PyType() string   { return "Context" }
func (*stateContext) PyModule() string { return "homeassistant.core" }

// PyGetAttr implements pyval.Attrer.
func (c *stateContext) PyGetAttr(name string) (any, bool) {
	switch name {
	case "id", "user_id", "parent_id":
		v, _ := c.c.AsDict().GetStr(name)
		return v, true
	}
	return nil, false
}

// PyJSON implements pyval.JSONMarshaler.
func (c *stateContext) PyJSON() any { return c.c.AsDict() }

// state is _get_state: the state of entityID, or nil after recording it.
func (r *Renderer) state(h *Hass, entityID string) *templateState {
	st := h.States.Get(entityID)
	if st == nil {
		r.collectEntity(entityID)
		return nil
	}
	return &templateState{r: r, h: h, st: st, collect: true}
}

// StateFromEntityID is TemplateStateFromEntityId, for a variable such as
// a template entity's this: the state of entityID when a render starts,
// an unknown state when there is none. It needs an environment with the
// state functions.
func (e *Env) StateFromEntityID(entityID string) any {
	return stateFromEntityID{h: e.hass, id: entityID}
}

type stateFromEntityID struct {
	h  *Hass
	id string
}

func (s stateFromEntityID) bind(r *Renderer) any {
	st := s.h.States.Get(s.id)
	if st == nil {
		now := time.Now()
		if r.env.Now != nil {
			now = r.env.Now()
		}
		var err error
		if st, err = core.NewState(s.id, "unknown", nil, time.Time{}, time.Time{}, time.Time{}, nil, now); err != nil {
			return nil
		}
	}
	return &templateState{r: r, h: s.h, st: st, collect: true, fromID: true}
}

// stateIfValid is _get_state_if_valid; a missing state is None.
func (r *Renderer) stateIfValid(h *Hass, entityID string) (any, error) {
	st := h.States.Get(entityID)
	if st == nil && !core.ValidEntityID(entityID) {
		return nil, templateError("Invalid entity ID '%s'", entityID)
	}
	if st == nil {
		r.collectEntity(entityID)
		return nil, nil
	}
	return &templateState{r: r, h: h, st: st, collect: true}, nil
}
