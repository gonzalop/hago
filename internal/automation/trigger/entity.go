package trigger

// This file is helpers/trigger/entity_trigger.py and the DomainSpec
// helpers of helpers/automation.py.

import (
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// The entity trigger behaviors.
const (
	behaviorFirst = "first"
	behaviorAll   = "all"
	behaviorEach  = "each"
)

// DomainSpec describes how to match and read an entity of a domain.
type DomainSpec = condition.DomainSpec

// manager returns the entity manager targets resolve with.
func (e *Env) manager() (*entity.Manager, error) {
	if e.Cond == nil || e.Cond.Manager == nil {
		return nil, &core.HomeAssistantError{Msg: "hago cannot resolve targets without an entity manager"}
	}
	m := e.Cond.Manager()
	if m == nil {
		return nil, &core.HomeAssistantError{Msg: "hago cannot resolve targets without an entity manager"}
	}
	return m, nil
}

// TrackedValue is _get_tracked_value: the spec's attribute (None when
// missing) or the state.
func TrackedValue(specs map[string]DomainSpec, st *core.State) any {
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

// entityTrigger is an EntityTriggerBase subclass.
type entityTrigger struct {
	specs map[string]DomainSpec
	// noBehavior is ENTITY_STATE_TRIGGER_SCHEMA (no behavior or for).
	noBehavior bool
	// excludedFrom are _excluded_from_states; nil is unavailable and
	// unknown.
	excludedFrom []string
	// allEntities is _primary_entities_only False.
	allEntities bool
	// validState is is_valid_state; nil is any state.
	validState func(st *core.State) bool
	// validTransition is is_valid_transition; nil is a changed state.
	validTransition func(from, to *core.State) bool
	// options is the options schema; nil is the base schema's.
	options func(e *Env) schema.Validator
	// optionsRequired is Required(options) without a default.
	optionsRequired bool
	// features are the supported features entity_filter requires (any
	// of them); 0 is none.
	features int64
	// include is a _should_include override, on top of the base check.
	include func(st *core.State) bool
	// configure makes the trigger of an instance from its options.
	configure func(e *Env, options *pyval.Dict) *entityTrigger
}

var excludedStates = []string{entity.StateUnavailable, entity.StateUnknown}

func excluded(s string, states []string) bool {
	return slices.Contains(states, s)
}

// backwardsCompatibleBehavior is _backwards_compatible_behavior.
func (e *Env) backwardsCompatibleBehavior(x any) (any, error) {
	replacement := ""
	switch x {
	case "any":
		replacement = behaviorEach
	case "last":
		replacement = behaviorAll
	default:
		return x, nil
	}
	if m, err := e.manager(); err == nil {
		version := "2027.1"
		_, _ = m.Registries().Issues.GetOrCreate("homeassistant", "deprecated_trigger_behavior_"+x.(string), registry.IssueCreate{
			BreaksInHAVersion: &version, Severity: "warning", TranslationKey: "deprecated_trigger_behavior",
			TranslationPlaceholders: pyval.DictOf("deprecated_behavior", x, "new_behavior", replacement),
		})
	}
	return replacement, nil
}

// entityOptions is the options schema of ENTITY_STATE_TRIGGER_SCHEMA(_WITH_BEHAVIOR)
// extended with fields (probatio's extend merges nested mappings).
func (e *Env) entityOptions(noBehavior bool, fields ...schema.Field) schema.Validator {
	if noBehavior {
		return schema.NewDict(schema.PreventExtra, fields...).Validate
	}
	return schema.NewDict(schema.PreventExtra, append([]schema.Field{
		f(schema.RequiredDefault("behavior", behaviorEach), schema.All(e.backwardsCompatibleBehavior,
			schema.In(behaviorFirst, behaviorAll, behaviorEach))),
		f(opt("for"), cv.PositiveTimePeriod),
	}, fields...)...).Validate
}

// entitySchema is the trigger's _schema with options validated by options.
func entitySchema(options schema.Validator, required bool) func(*Env, *pyval.Dict) (*pyval.Dict, error) {
	key := schema.RequiredDefault("options", pyval.NewDict())
	if required {
		key = req("options")
	}
	s := schema.NewDict(schema.PreventExtra, f(req("target"), entity.TargetFields), f(key, options)).Validate
	return func(_ *Env, config *pyval.Dict) (*pyval.Dict, error) {
		v, err := s(config)
		if err != nil {
			return nil, err
		}
		return v.(*pyval.Dict), nil
	}
}

// class is the trigger as a Trigger class.
func (t *entityTrigger) class() *class {
	return &class{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			if t.options != nil {
				return entitySchema(t.options(e), t.optionsRequired)(e, config)
			}
			return entitySchema(e.entityOptions(t.noBehavior), false)(e, config)
		},
		attachTarget: t.attach,
	}
}

func (t *entityTrigger) isValidState(st *core.State) bool {
	return t.validState == nil || t.validState(st)
}

func (t *entityTrigger) isValidTransition(from, to *core.State) bool {
	if t.validTransition == nil {
		return from.State != to.State
	}
	return t.validTransition(from, to)
}

// shouldInclude is _should_include.
func (t *entityTrigger) shouldInclude(st *core.State) bool {
	return !excluded(st.State, excludedStates) && (t.include == nil || t.include(st))
}

// countMatches is count_matches over the event's states.
func (t *entityTrigger) countMatches(ids entity.IDSet, states map[string]*core.State) (matches, included int) {
	for id := range ids {
		st := states[id]
		if st == nil || !t.shouldInclude(st) {
			continue
		}
		included++
		if t.isValidState(st) {
			matches++
		}
	}
	return matches, included
}

// combinedStillValid is _combined_state_still_valid.
func (t *entityTrigger) combinedStillValid(behavior string, ids entity.IDSet, states map[string]*core.State) bool {
	matches, included := t.countMatches(ids, states)
	if behavior == behaviorFirst {
		return matches >= 1
	}
	return included > 0 && matches == included
}

// pendingTimer is a `for:` timer; it fires only while still pending.
type pendingTimer struct{ cancel func() }

// attach is EntityTriggerBase.async_attach_runner.
func (t *entityTrigger) attach(e *Env, options, target *pyval.Dict, run Runner, _ *Info) (func(), error) {
	m, err := e.manager()
	if err != nil {
		return nil, err
	}
	if t.configure != nil {
		t = t.configure(e, options)
	}
	behavior := behaviorEach
	if b, ok := options.GetStr("behavior"); ok {
		behavior = pyval.Str(b)
	}
	forValue, hasFor := options.GetStr("for")
	var duration time.Duration
	if td, ok := forValue.(pyval.TimeDelta); ok {
		duration = td.Duration()
	}
	excludedFrom := t.excludedFrom
	if excludedFrom == nil {
		excludedFrom = excludedStates
	}
	var mu sync.Mutex
	pending := map[string]*pendingTimer{}
	cancelKey := func(key string) {
		if p, ok := pending[key]; ok {
			delete(pending, key)
			p.cancel()
		}
	}

	// cancelInvalidated is _cancel_invalidated_timers; mu is held.
	cancelInvalidated := func(data *entity.TargetStateChanged) {
		if behavior == behaviorEach {
			if _, ok := pending[data.EntityID]; !ok {
				return
			}
			to := stateOf(data.Event.Data, "new_state")
			if to == nil || excluded(to.State, excludedStates) || !t.isValidState(to) {
				cancelKey(data.EntityID)
			}
			return
		}
		if _, ok := pending[behavior]; !ok {
			return
		}
		if !t.combinedStillValid(behavior, data.Targeted, data.States) {
			cancelKey(behavior)
		}
	}

	listener := func(data *entity.TargetStateChanged) {
		ev := data.Event
		id := data.EntityID
		from, to := stateOf(ev.Data, "old_state"), stateOf(ev.Data, "new_state")
		mu.Lock()
		if len(pending) > 0 {
			cancelInvalidated(data)
		}
		mu.Unlock()
		if from == nil || to == nil || excluded(to.State, excludedStates) || !t.isValidState(to) {
			return
		}
		if excluded(from.State, excludedFrom) || !t.isValidTransition(from, to) {
			return
		}
		switch behavior {
		case behaviorAll:
			if matches, included := t.countMatches(data.Targeted, data.States); matches != included {
				return
			}
		case behaviorFirst:
			if matches, _ := t.countMatches(data.Targeted, data.States); matches != 1 {
				return
			}
		}
		var forPayload any
		if hasFor {
			forPayload = forValue
		}
		callAction := func() {
			run(pyval.DictOf("entity_id", id, "from_state", from, "to_state", to, "for", forPayload), "state of "+id, ev.Context)
		}
		if duration == 0 {
			callAction()
			return
		}
		key := id
		if behavior != behaviorEach {
			key = behavior
		}
		mu.Lock()
		defer mu.Unlock()
		cancelKey(key)
		p := &pendingTimer{}
		p.cancel = e.Hass.CallLater(duration, func(time.Time) {
			mu.Lock()
			if pending[key] != p {
				mu.Unlock()
				return
			}
			delete(pending, key)
			mu.Unlock()
			callAction()
		})
		pending[key] = p
	}

	// handleEntitiesUpdate re-validates pending timers on target changes.
	var update entity.TargetUpdateFunc
	if duration != 0 {
		update = func(_, removed entity.IDSet, states map[string]*core.State) {
			mu.Lock()
			defer mu.Unlock()
			for id := range removed {
				cancelKey(id)
			}
			if _, ok := pending[behavior]; !ok {
				return
			}
			ids := entity.IDSet{}
			for id := range states {
				ids[id] = struct{}{}
			}
			if !t.combinedStillValid(behavior, ids, states) {
				cancelKey(behavior)
			}
		}
	}
	filter := func(ids entity.IDSet) entity.IDSet {
		out := condition.FilterByDomainSpecs(m, t.specs, ids)
		if t.features != 0 {
			for id := range out {
				if !condition.SupportsFeature(m, id, t.features) {
					delete(out, id)
				}
			}
		}
		return out
	}
	unsub, err := m.TrackTarget(target, listener, filter, update, !t.allEntities)
	if err != nil {
		return nil, err
	}
	return func() {
		unsub()
		mu.Lock()
		defer mu.Unlock()
		for k := range pending {
			cancelKey(k)
		}
	}, nil
}

func specsOf(domains ...string) map[string]DomainSpec {
	out := map[string]DomainSpec{}
	for _, d := range domains {
		out[d] = DomainSpec{}
	}
	return out
}

// targetState is make_entity_target_state_trigger.
func targetState(specs map[string]DomainSpec, to ...any) *entityTrigger {
	return &entityTrigger{specs: specs,
		validState: func(st *core.State) bool { return inValues(TrackedValue(specs, st), to) },
		validTransition: func(from, st *core.State) bool {
			v := TrackedValue(specs, from)
			return !pyval.Equal(v, TrackedValue(specs, st)) && !inValues(v, to)
		},
	}
}

// transition is make_entity_transition_trigger.
func transition(specs map[string]DomainSpec, from, to []any) *entityTrigger {
	return &entityTrigger{specs: specs,
		validState: func(st *core.State) bool { return inValues(TrackedValue(specs, st), to) },
		validTransition: func(f, st *core.State) bool {
			v := TrackedValue(specs, f)
			return !pyval.Equal(v, TrackedValue(specs, st)) && inValues(v, from)
		},
	}
}

// origin is make_entity_origin_state_trigger.
func origin(specs map[string]DomainSpec, from any) *entityTrigger {
	return &entityTrigger{specs: specs,
		validState: func(st *core.State) bool { return !pyval.Equal(TrackedValue(specs, st), from) },
		validTransition: func(f, st *core.State) bool {
			return pyval.Equal(TrackedValue(specs, f), from) && !pyval.Equal(TrackedValue(specs, st), from)
		},
	}
}

// stateless is StatelessEntityTriggerBase: any change from a state other
// than unavailable, unknown included.
func stateless(specs map[string]DomainSpec) *entityTrigger {
	return &entityTrigger{specs: specs, noBehavior: true, excludedFrom: []string{entity.StateUnavailable}}
}

// numericChanged is EntityNumericalStateChangedTriggerBase (and its
// WithUnit variant) over n.
func numericChanged(n *condition.Numeric, allEntities bool) *entityTrigger {
	t := &entityTrigger{specs: n.Specs, noBehavior: true, allEntities: allEntities, include: n.Include}
	t.options = func(e *Env) schema.Validator {
		return e.entityOptions(true, f(req("threshold"), n.Selector("changed")))
	}
	t.configure = func(e *Env, o *pyval.Dict) *entityTrigger {
		th := condition.ThresholdsOf(o)
		out := *t
		out.configure = nil
		out.validState = func(st *core.State) bool { return n.Valid(e.Hass, th, st) }
		out.validTransition = func(from, to *core.State) bool {
			a, okA := n.Tracked(from)
			b, okB := n.Tracked(to)
			return okA != okB || (okA && a != b)
		}
		return &out
	}
	return t
}

// numericCrossed is EntityNumericalStateCrossedThresholdTriggerBase (and
// its WithUnit variant, whose options default to {}) over n.
func numericCrossed(n *condition.Numeric, allEntities bool) *entityTrigger {
	t := &entityTrigger{specs: n.Specs, allEntities: allEntities, include: n.Include, optionsRequired: n.Converter == nil}
	t.options = func(e *Env) schema.Validator {
		return e.entityOptions(false, f(req("threshold"), n.Selector("crossed")))
	}
	t.configure = func(e *Env, o *pyval.Dict) *entityTrigger {
		th := condition.ThresholdsOf(o)
		out := *t
		out.configure = nil
		out.validState = func(st *core.State) bool { return n.Valid(e.Hass, th, st) }
		out.validTransition = func(from, _ *core.State) bool { return !n.Valid(e.Hass, th, from) }
		return &out
	}
	return t
}

// numericPair are a platform's changed and crossed_threshold triggers.
func numericPair(prefix string, n *condition.Numeric, allEntities bool) map[string]*class {
	return map[string]*class{
		prefix + "changed":           numericChanged(n, allEntities).class(),
		prefix + "crossed_threshold": numericCrossed(n, allEntities).class(),
	}
}
