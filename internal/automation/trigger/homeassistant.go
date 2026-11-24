package trigger

import (
	"context"
	"maps"
	"sync"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// Loggers of the platform modules.
const (
	loggerState        = "homeassistant.components.homeassistant.triggers.state"
	loggerNumericState = "homeassistant.components.homeassistant.triggers.numeric_state"
	loggerTemplate     = "homeassistant.components.template.trigger"
)

// homeassistantPlatforms are the homeassistant.triggers modules.
var homeassistantPlatforms = map[string]*platform{
	"homeassistant": {validate: schemaOf(func(s *schemas) schema.Validator { return s.homeassistant }), attach: attachHomeAssistant},
	"event":         {validate: schemaOf(func(s *schemas) schema.Validator { return s.event }), attach: attachEvent},
	"numeric_state": {validate: validateNumericState, attach: attachNumericState},
	"state":         {validate: validateState, attach: attachState},
	"time":          {validate: schemaOf(func(s *schemas) schema.Validator { return s.time }), attach: attachTime},
	"time_pattern":  {validate: schemaOf(func(s *schemas) schema.Validator { return s.timePattern }), attach: attachTimePattern},
}

var templatePlatform = &platform{validate: schemaOf(func(s *schemas) schema.Validator { return s.template }), attach: attachTemplate}

func schemaOf(pick func(*schemas) schema.Validator) func(*Env, *schemas, *pyval.Dict) (*pyval.Dict, error) {
	return func(_ *Env, s *schemas, config *pyval.Dict) (*pyval.Dict, error) {
		out, err := pick(s)(config)
		if err != nil {
			return nil, err
		}
		return out.(*pyval.Dict), nil
	}
}

// resolveEntityIDs is the er.async_validate_entity_ids step of the state
// and numeric_state validators.
func (e *Env) resolveEntityIDs(config *pyval.Dict) (*pyval.Dict, error) {
	ids, _ := config.GetStr("entity_id")
	v, err := cv.EntityIDsOrUUIDs(ids)
	if err != nil {
		return nil, err
	}
	var reg *registry.EntityRegistry
	if e.Cond.Entities != nil {
		reg = e.Cond.Entities()
	}
	l, err := condition.ValidateEntityIDs(reg, v.(*pyval.List))
	if err != nil {
		return nil, err
	}
	_ = config.Set("entity_id", l)
	return config, nil
}

func validateState(e *Env, s *schemas, config *pyval.Dict) (*pyval.Dict, error) {
	sch := s.stateState
	if _, ok := config.GetStr("attribute"); ok {
		sch = s.stateAttribute
	}
	out, err := sch(config)
	if err != nil {
		return nil, err
	}
	return e.resolveEntityIDs(out.(*pyval.Dict))
}

func validateNumericState(e *Env, s *schemas, config *pyval.Dict) (*pyval.Dict, error) {
	out, err := s.numericState(config)
	if err != nil {
		return nil, err
	}
	return e.resolveEntityIDs(out.(*pyval.Dict))
}

func strList(v any) []string {
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]string, len(l.Items))
	for i, x := range l.Items {
		out[i], _ = x.(string)
	}
	return out
}

func get(d *pyval.Dict, key string) any {
	v, _ := d.GetStr(key)
	return v
}

func has(d *pyval.Dict, key string) bool {
	_, ok := d.GetStr(key)
	return ok
}

func attachHomeAssistant(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	h := e.Hass
	event := get(config, "event")
	if event == "shutdown" {
		return h.AddShutdownJob(func(context.Context) {
			action(info.payload("platform", "homeassistant", "event", event, "description", "Home Assistant stopping"), nil)
		}), nil
	}
	// Only fires if armed before homeassistant_started.
	return h.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
		action(info.payload("platform", "homeassistant", "event", event, "description", "Home Assistant starting"), nil)
	}), nil
}

func homeassistantClasses() map[string]*class {
	sysOpts := optionsSchema(true, schema.NewDict(schema.PreventExtra).Validate)
	sysState := func(desc string, isSet func(core.SystemState) bool, payload func(core.SystemState) *pyval.Dict) *class {
		return &class{
			validate: sysOpts,
			attach: func(e *Env, _ *pyval.Dict, run Runner, _ *Info) (func(), error) {
				var mu sync.Mutex
				wasSet := isSet(e.Hass.SystemState())
				return e.Hass.SubscribeSystemState(func(st core.SystemState) {
					nowSet := isSet(st)
					mu.Lock()
					fire := nowSet && !wasSet
					wasSet = nowSet
					mu.Unlock()
					if fire {
						run(payload(st), desc, nil)
					}
				}), nil
			},
		}
	}
	noOpts := schema.NewDict(schema.PreventExtra).Validate
	return map[string]*class{
		"host_reboot_required": sysState("host reboot required",
			func(s core.SystemState) bool { return s.HostRebootRequired },
			func(core.SystemState) *pyval.Dict { return pyval.NewDict() }),
		"restart_required": sysState("Home Assistant restart required",
			func(s core.SystemState) bool { return s.RestartRequired() },
			func(s core.SystemState) *pyval.Dict {
				items := make([]any, len(s.RestartSources))
				for i, src := range s.RestartSources {
					items[i] = src
				}
				return pyval.DictOf("sources", pyval.NewList(items...))
			}),
		"updated": {
			validate: func(_ *Env, config *pyval.Dict) (*pyval.Dict, error) {
				out, err := noOpts(config)
				if err != nil {
					return nil, err
				}
				return out.(*pyval.Dict), nil
			},
			attach: func(e *Env, _ *pyval.Dict, run Runner, _ *Info) (func(), error) {
				prev := e.Hass.PreviousVersion
				if prev == "" {
					return func() {}, nil
				}
				return e.Hass.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
					run(pyval.DictOf("from_version", prev, "to_version", compat.HAVersion),
						"Home Assistant updated", nil)
				}), nil
			},
		},
	}
}

// attachEvent is the event platform's async_attach_trigger.
func attachEvent(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	vars := info.variables()
	rendered, err := cv.RenderComplex(get(config, "event_type"), vars, true)
	if err != nil {
		return nil, err
	}
	var types []string
	for _, t := range rendered.(*pyval.List).Items {
		s := pyval.Str(t)
		if s == core.EventStateReported {
			return nil, &core.HomeAssistantError{Msg: "Can't listen to state_reported in event trigger"}
		}
		types = append(types, s)
	}
	var dataMatch func(*pyval.Dict) bool
	if has(config, "event_data") {
		want, err := cv.RenderComplex(get(config, "event_data"), vars, true)
		if err != nil {
			return nil, err
		}
		if w := want.(*pyval.Dict); w.Len() > 0 {
			dataMatch = func(d *pyval.Dict) bool { return matchSchema(w, d) }
		}
	}
	var ctxMatch func(*pyval.Dict) bool
	if has(config, "context") {
		want, err := cv.RenderComplex(get(config, "context"), vars, true)
		if err != nil {
			return nil, err
		}
		if w := want.(*pyval.Dict); w.Len() > 0 {
			ctxMatch = func(d *pyval.Dict) bool { return matchContext(w, d) }
		}
	}
	handle := func(ev *core.Event) {
		if ctxMatch != nil && !ctxMatch(ev.Context.AsDict()) {
			return
		}
		action(info.payload("platform", "event", "event", ev, "description", "event '"+ev.Type+"'"), ev.Context)
	}
	var filter core.EventFilter
	if dataMatch != nil {
		filter = func(d *pyval.Dict) bool {
			if d == nil {
				d = pyval.NewDict()
			}
			return dataMatch(d)
		}
	}
	var removes []func()
	cleanup := func() {
		for _, r := range removes {
			r()
		}
	}
	for _, t := range types {
		r, err := e.Hass.Bus.Listen(t, handle, filter)
		if err != nil {
			cleanup()
			return nil, err
		}
		removes = append(removes, r)
		if e.OnEventListen != nil && t != "" && t != core.MatchAll {
			if unsub := e.OnEventListen(t); unsub != nil {
				removes = append(removes, unsub)
			}
		}
	}
	return cleanup, nil
}

// matchSchema is probatio.Schema(want, extra=ALLOW_EXTRA, required=True)
// over rendered values: dicts nest, a list accepts a list whose items
// each equal one of its items, anything else must be equal.
func matchSchema(want, got any) bool {
	switch w := want.(type) {
	case *pyval.Dict:
		g, ok := got.(*pyval.Dict)
		if !ok {
			return false
		}
		for i := range w.Len() {
			k, wv := w.At(i)
			gv, ok := g.Get(k)
			if !ok || !matchSchema(wv, gv) {
				return false
			}
		}
		return true
	case *pyval.List:
		g, ok := got.(*pyval.List)
		if !ok {
			return false
		}
		if len(w.Items) == 0 {
			return len(g.Items) == 0
		}
		for _, item := range g.Items {
			found := false
			for _, wv := range w.Items {
				if matchSchema(wv, item) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	return pyval.Equal(want, got)
}

// matchContext is the context filter: a list value lists the accepted
// values.
func matchContext(want, got *pyval.Dict) bool {
	for i := range want.Len() {
		k, wv := want.At(i)
		gv, ok := got.Get(k)
		if !ok {
			return false
		}
		if l, isList := wv.(*pyval.List); isList {
			in := false
			for _, x := range l.Items {
				if pyval.Equal(x, gv) {
					in = true
					break
				}
			}
			if !in {
				return false
			}
		} else if !pyval.Equal(wv, gv) {
			return false
		}
	}
	return true
}

// stateMatch is process_state_match.
func stateMatch(param any, invert bool) func(any) bool {
	switch p := param.(type) {
	case nil:
		return func(any) bool { return !invert }
	case string:
		if p == "*" {
			return func(any) bool { return !invert }
		}
	case *pyval.List, *pyval.Dict, pyval.Tuple, *pyval.Set:
		return func(v any) bool {
			in, _ := pyval.Contains(p, v)
			return in != invert
		}
	}
	return func(v any) bool { return pyval.Equal(v, param) != invert }
}

func matcher(config *pyval.Dict, key, notKey string) func(any) bool {
	if v := get(config, key); v != nil {
		return stateMatch(v, false)
	}
	if v := get(config, notKey); v != nil {
		return stateMatch(v, true)
	}
	return stateMatch(nil, false)
}

func valueOf(st *core.State, attribute any) any {
	if st == nil {
		return nil
	}
	if attribute == nil {
		return st.State
	}
	v, _ := st.Attributes.Get(attribute)
	return v
}

// renderPeriod renders a for: config into a timedelta.
func renderPeriod(timeDelta any, vars map[string]any) (pyval.TimeDelta, error) {
	out, err := cv.RenderComplex(timeDelta, vars, false)
	if err == nil {
		out, err = cv.PositiveTimePeriod(out)
	}
	if err != nil {
		return pyval.TimeDelta{}, err
	}
	return out.(pyval.TimeDelta), nil
}

func withTrigger(vars map[string]any, trig *pyval.Dict) map[string]any {
	out := make(map[string]any, len(vars)+1)
	maps.Copy(out, vars)
	out["trigger"] = trig
	return out
}

// attachState is the state platform's async_attach_trigger.
func attachState(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	h := e.Hass
	ids := strList(get(config, "entity_id"))
	matchFrom := matcher(config, "from", "not_from")
	matchTo := matcher(config, "to", "not_to")
	timeDelta := get(config, "for")
	matchAll := !has(config, "from") && !has(config, "not_from") && !has(config, "not_to") && !has(config, "to")
	attribute := get(config, "attribute")
	var mu sync.Mutex
	unsubSame := map[string]func(){}
	period := map[string]pyval.TimeDelta{}
	listener := func(ev *core.Event) {
		entity := pyval.Str(get(ev.Data, "entity_id"))
		from, to := stateOf(ev.Data, "old_state"), stateOf(ev.Data, "new_state")
		oldValue, newValue := valueOf(from, attribute), valueOf(to, attribute)
		if attribute != nil && pyval.Equal(oldValue, newValue) {
			return
		}
		if !matchFrom(oldValue) || !matchTo(newValue) || (!matchAll && pyval.Equal(oldValue, newValue)) {
			return
		}
		callAction := func() {
			forValue := timeDelta
			if pyval.Truthy(timeDelta) {
				mu.Lock()
				forValue = period[entity]
				mu.Unlock()
			}
			action(info.payload("platform", info.platformType("state"), "entity_id", entity, "from_state", stateValue(from),
				"to_state", stateValue(to), "for", forValue, "attribute", attribute,
				"description", "state of "+entity), ev.Context)
		}
		if !pyval.Truthy(timeDelta) {
			callAction()
			return
		}
		vars := withTrigger(info.variables(), pyval.DictOf("platform", info.platformType("state"), "entity_id", entity,
			"from_state", stateValue(from), "to_state", stateValue(to)))
		p, err := renderPeriod(timeDelta, vars)
		if err != nil {
			h.Log.Error("Error rendering '"+info.Name+"' for template: "+err.Error(), "logger", loggerState)
			return
		}
		fromOnly := has(config, "from") && !has(config, "to")
		check := func(_ string, _, st *core.State) bool {
			if st == nil {
				return false
			}
			cur := valueOf(st, attribute)
			if fromOnly {
				return !pyval.Equal(cur, oldValue)
			}
			return pyval.Equal(cur, newValue)
		}
		mu.Lock()
		period[entity] = p
		mu.Unlock()
		remove := trackSameState(h, p, callAction, check, []string{entity})
		mu.Lock()
		unsubSame[entity] = remove
		mu.Unlock()
	}
	unsub := h.TrackStateChangeEvent(ids, listener)
	return func() {
		unsub()
		mu.Lock()
		removes := unsubSame
		unsubSame = map[string]func(){}
		mu.Unlock()
		for _, r := range removes {
			r()
		}
	}, nil
}

func attributeKey(attribute any) *string {
	if attribute == nil {
		return nil
	}
	s := pyval.Str(attribute)
	return &s
}

// attachNumericState is the numeric_state platform's async_attach_trigger.
func attachNumericState(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	h := e.Hass
	ids := strList(get(config, "entity_id"))
	below, above := get(config, "below"), get(config, "above")
	timeDelta := get(config, "for")
	tpl, _ := get(config, "value_template").(*cv.Template)
	attribute := get(config, "attribute")
	attr := attributeKey(attribute)
	var mu sync.Mutex
	unsubSame := map[string]func(){}
	armed := map[string]bool{}
	period := map[string]pyval.TimeDelta{}
	variables := func(entity string) map[string]any {
		return withTrigger(info.variables(), pyval.DictOf("platform", info.platformType("numeric_state"), "entity_id", entity,
			"below", below, "above", above, "attribute", attribute))
	}
	check := func(entity string, st *core.State) (bool, error) {
		return e.Cond.NumericStateOf(context.Background(), st, below, above, tpl, variables(entity), attr)
	}
	for _, id := range ids {
		ok, err := e.Cond.NumericState(context.Background(), id, below, above, tpl, variables(id), attr)
		if err != nil {
			h.Log.Warn("Error initializing '"+info.Name+"' trigger: "+err.Error(), "logger", loggerNumericState)
			continue
		}
		if !ok {
			armed[id] = true
		}
	}
	listener := func(ev *core.Event) {
		entity := pyval.Str(get(ev.Data, "entity_id"))
		from, to := stateOf(ev.Data, "old_state"), stateOf(ev.Data, "new_state")
		if to == nil {
			return
		}
		callAction := func() {
			forValue := timeDelta
			if pyval.Truthy(timeDelta) {
				mu.Lock()
				forValue = period[entity]
				mu.Unlock()
			}
			action(info.payload("platform", info.platformType("numeric_state"), "entity_id", entity, "below", below, "above", above,
				"from_state", stateValue(from), "to_state", to, "for", forValue,
				"description", "numeric state of "+entity), to.Context)
		}
		matching, err := check(entity, to)
		if err != nil {
			h.Log.Warn("Error in '"+info.Name+"' trigger: "+err.Error(), "logger", loggerNumericState)
			return
		}
		mu.Lock()
		if !matching {
			armed[entity] = true
			mu.Unlock()
			return
		}
		if !armed[entity] {
			mu.Unlock()
			return
		}
		delete(armed, entity)
		mu.Unlock()
		if !pyval.Truthy(timeDelta) {
			callAction()
			return
		}
		p, err := renderPeriod(timeDelta, variables(entity))
		if err != nil {
			h.Log.Error("Error rendering '"+info.Name+"' for template: "+err.Error(), "logger", loggerNumericState)
			return
		}
		mu.Lock()
		period[entity] = p
		mu.Unlock()
		same := func(id string, _, st *core.State) bool {
			if st == nil {
				return false
			}
			ok, err := check(id, st)
			return err == nil && ok
		}
		remove := trackSameState(h, p, callAction, same, []string{entity})
		mu.Lock()
		unsubSame[entity] = remove
		mu.Unlock()
	}
	unsub := h.TrackStateChangeEvent(ids, listener)
	return func() {
		unsub()
		mu.Lock()
		removes := unsubSame
		unsubSame = map[string]func(){}
		mu.Unlock()
		for _, r := range removes {
			r()
		}
	}, nil
}

// attachTimePattern is the time_pattern platform's async_attach_trigger.
func attachTimePattern(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	hours, minutes, seconds := get(config, "hours"), get(config, "minutes"), get(config, "seconds")
	if minutes == nil && hours != nil {
		minutes = int64(0)
	}
	if seconds == nil && minutes != nil {
		seconds = int64(0)
	}
	return e.Hass.TrackTimeChange(hours, minutes, seconds, true, func(now timeT) {
		action(info.payload("platform", "time_pattern", "now", e.localDateTime(now), "description", "time pattern"), nil)
	})
}
