package condition

// This file is helpers/condition/entity_condition.py.

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// DomainSpec describes how to match and read an entity of a domain.
type DomainSpec struct {
	// DeviceClass is the device class the entity must have; "" is any.
	DeviceClass string
	// ValueSource is the attribute the value comes from; "" is the state.
	ValueSource string
	// Target is the cover conditions' target_value.
	Target any
}

// The entity condition behaviors.
const (
	behaviorAny = "any"
	behaviorAll = "all"
)

func (e *Env) manager() (*entity.Manager, error) {
	var m *entity.Manager
	if e.Manager != nil {
		m = e.Manager()
	}
	if m == nil {
		return nil, &core.HomeAssistantError{Msg: "hago cannot resolve targets without an entity manager"}
	}
	return m, nil
}

// FilterByDomainSpecs is filter_by_domain_specs.
func FilterByDomainSpecs(m *entity.Manager, specs map[string]DomainSpec, ids entity.IDSet) entity.IDSet {
	out := entity.IDSet{}
	for id := range ids {
		domain, _, _ := strings.Cut(id, ".")
		spec, ok := specs[domain]
		if !ok {
			continue
		}
		if spec.DeviceClass != "" {
			dc, known := m.DeviceClassOrUndefined(id)
			if !known || dc != spec.DeviceClass {
				continue
			}
		}
		out[id] = struct{}{}
	}
	return out
}

// SupportsFeature is supports_feature: the entity's supported features
// (state attribute, else registry entry) include one of features; false
// for an unknown entity.
func SupportsFeature(m *entity.Manager, id string, features int64) bool {
	var have int64
	if st := m.Hass().States.Get(id); st != nil {
		v, _ := st.Attributes.GetStr("supported_features")
		have, _ = v.(int64)
	} else if e := m.Registries().Entities.Get(id); e != nil {
		have = e.SupportedFeatures
	} else {
		return false
	}
	return have&features != 0
}

func trackedValue(specs map[string]DomainSpec, st *core.State) any {
	spec := specs[st.Domain]
	if spec.ValueSource == "" {
		return st.State
	}
	v, _ := st.Attributes.GetStr(spec.ValueSource)
	return v
}

func inValues(v any, values []any) bool {
	for _, x := range values {
		if pyval.Equal(v, x) {
			return true
		}
	}
	return false
}

// entityCondition is an EntityConditionBase subclass.
type entityCondition struct {
	specs map[string]DomainSpec
	// allEntities is _primary_entities_only False.
	allEntities bool
	// validState is is_valid_state.
	validState func(st *core.State) bool
	// lastChanged is not _needs_duration_tracking: `for` reads
	// last_changed.
	lastChanged bool
	// fields extend the options schema; required makes options required.
	fields   []schema.Field
	required bool
	// features are the supported features entity_filter requires (any
	// of them); 0 is none.
	features int64
	// include is a _should_include override, on top of the base check.
	include func(st *core.State) bool
	// configure makes the condition of an instance from its options.
	configure func(h *core.Hass, options *pyval.Dict) *entityCondition
}

// platform is the condition as a platformCondition.
func (c *entityCondition) platform() *platformCondition {
	fields := append([]schema.Field{
		schema.F(schema.RequiredDefault("behavior", behaviorAny), schema.In(behaviorAny, behaviorAll)),
		schema.F(schema.Optional("for"), acv.PositiveTimePeriod),
	}, c.fields...)
	key := schema.RequiredDefault("options", pyval.NewDict())
	if c.required {
		key = schema.Required("options")
	}
	return &platformCondition{
		options: schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("target"), entity.TargetFields),
			schema.F(key, schema.NewDict(schema.PreventExtra, fields...).Validate),
		).Validate,
		makeTarget: c.make,
	}
}

// entityChecker is an EntityConditionBase instance.
type entityChecker struct {
	c        *entityCondition
	m        *entity.Manager
	sel      *entity.TargetSelection
	all      bool
	duration time.Duration

	mu         sync.Mutex
	validSince map[string]time.Time
	unload     func()
}

func (c *entityCondition) make(e *Env, options, target *pyval.Dict) (Checker, error) {
	m, err := e.manager()
	if err != nil {
		return nil, err
	}
	if c.configure != nil {
		c = c.configure(m.Hass(), options)
	}
	ch := &entityChecker{c: c, m: m, sel: entity.NewTargetSelection(target), validSince: map[string]time.Time{}}
	b, _ := options.GetStr("behavior")
	ch.all = b == behaviorAll
	if v, ok := options.GetStr("for"); ok {
		td, _ := v.(pyval.TimeDelta)
		ch.duration = td.Duration()
	}
	if ch.duration == 0 || c.lastChanged {
		return ch, nil
	}
	// _async_setup: track when entities enter or leave a valid state.
	unsub, err := m.TrackTarget(target, func(d *entity.TargetStateChanged) {
		to := stateOf(d.Event.Data, "new_state")
		ch.updateValidSince(d.EntityID, to)
	}, ch.filter, func(added, removed entity.IDSet, _ map[string]*core.State) {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		for id := range removed {
			delete(ch.validSince, id)
		}
		// _async_prime_valid_since without a recorder: the live anchor.
		for id := range added {
			if st := m.Hass().States.Get(id); st != nil && ch.shouldInclude(st) && c.validState(st) {
				ch.validSince[id] = ch.stateValidSince(st)
			}
		}
	}, !c.allEntities)
	if err != nil {
		return nil, err
	}
	ch.unload = unsub
	return ch, nil
}

func stateOf(d *pyval.Dict, key string) *core.State {
	v, _ := d.GetStr(key)
	st, _ := v.(*core.State)
	return st
}

// Unload implements Unloader.
func (ch *entityChecker) Unload() {
	ch.mu.Lock()
	u := ch.unload
	ch.unload = nil
	ch.mu.Unlock()
	if u != nil {
		u()
	}
}

func (ch *entityChecker) filter(ids entity.IDSet) entity.IDSet {
	out := FilterByDomainSpecs(ch.m, ch.c.specs, ids)
	if ch.c.features != 0 {
		for id := range out {
			if !SupportsFeature(ch.m, id, ch.c.features) {
				delete(out, id)
			}
		}
	}
	return out
}

func (ch *entityChecker) shouldInclude(st *core.State) bool {
	return st.State != entity.StateUnavailable && st.State != entity.StateUnknown &&
		(ch.c.include == nil || ch.c.include(st))
}

// stateValidSince is _state_valid_since.
func (ch *entityChecker) stateValidSince(st *core.State) time.Time {
	if ch.c.specs[st.Domain].ValueSource == "" {
		return st.LastChanged
	}
	return st.LastUpdated
}

// updateValidSince is _update_valid_since.
func (ch *entityChecker) updateValidSince(id string, st *core.State) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if st != nil && ch.shouldInclude(st) && ch.c.validState(st) {
		if _, ok := ch.validSince[id]; !ok {
			ch.validSince[id] = ch.stateValidSince(st)
		}
		return
	}
	delete(ch.validSince, id)
}

// Check is _async_check.
func (ch *entityChecker) Check(context.Context, map[string]any) (Result, error) {
	ids := ch.filter(ch.m.ExtractReferenced(ch.sel, false, !ch.c.allEntities).All())
	var states []*core.State
	for id := range ids {
		if st := ch.m.Hass().States.Get(id); st != nil && ch.shouldInclude(st) {
			states = append(states, st)
		}
	}
	match := func(st *core.State) bool {
		if !ch.c.validState(st) {
			return false
		}
		if ch.duration == 0 {
			return true
		}
		cutoff := ch.m.Hass().Now().Add(-ch.duration)
		if ch.c.lastChanged {
			return !st.LastChanged.After(cutoff)
		}
		ch.mu.Lock()
		since, ok := ch.validSince[st.EntityID]
		ch.mu.Unlock()
		return ok && !since.After(cutoff)
	}
	if ch.all {
		for _, st := range states {
			if !match(st) {
				return False, nil
			}
		}
		return True, nil
	}
	if slices.ContainsFunc(states, match) {
		return True, nil
	}
	return False, nil
}

// stateCondition is make_entity_state_condition (EntityStateConditionBase).
func stateCondition(specs map[string]DomainSpec, states ...any) *entityCondition {
	single := len(states) == 1
	for _, s := range specs {
		if s.ValueSource != "" {
			single = false
		}
	}
	return &entityCondition{specs: specs, lastChanged: single,
		validState: func(st *core.State) bool { return inValues(trackedValue(specs, st), states) }}
}
