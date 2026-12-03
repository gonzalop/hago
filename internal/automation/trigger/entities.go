package trigger

// The entity trigger platforms (components/<domain>/trigger.py).

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	on  = "on"
	off = "off"
)

// coverTrigger is CoverTriggerBase with make_cover_opened_trigger /
// make_cover_closed_trigger's domain specs: covers by their is_closed
// attribute, binary sensors by their state.
func coverTrigger(opened bool, deviceClasses map[string]string) *entityTrigger {
	specs := map[string]DomainSpec{}
	for domain, dc := range deviceClasses {
		if domain == "cover" {
			specs[domain] = DomainSpec{DeviceClass: dc, ValueSource: "is_closed", Target: !opened}
			continue
		}
		target := off
		if opened {
			target = on
		}
		specs[domain] = DomainSpec{DeviceClass: dc, Target: target}
	}
	return &entityTrigger{specs: specs,
		validState: func(st *core.State) bool { return pyval.Equal(TrackedValue(specs, st), specs[st.Domain].Target) },
		validTransition: func(from, to *core.State) bool {
			v := TrackedValue(specs, from)
			return v != nil && !pyval.Equal(v, TrackedValue(specs, to))
		},
	}
}

func coverPair(prefix string, deviceClasses map[string]string) map[string]*class {
	return map[string]*class{
		prefix + "opened": coverTrigger(true, deviceClasses).class(),
		prefix + "closed": coverTrigger(false, deviceClasses).class(),
	}
}

func binaryAndCover(dc string) map[string]string {
	return map[string]string{"binary_sensor": dc, "cover": dc}
}

func deviceClassSpec(domain, dc string) map[string]DomainSpec {
	return map[string]DomainSpec{domain: {DeviceClass: dc}}
}

func attrSpec(domain, attr string) map[string]DomainSpec {
	return map[string]DomainSpec{domain: {ValueSource: attr}}
}

// detectedCleared are the binary sensor detected/cleared triggers.
func detectedCleared(dc string) map[string]*class {
	specs := deviceClassSpec("binary_sensor", dc)
	return map[string]*class{"detected": targetState(specs, on).class(), "cleared": targetState(specs, off).class()}
}

func onOff(specs map[string]DomainSpec) map[string]*class {
	return map[string]*class{"turned_on": targetState(specs, on).class(), "turned_off": targetState(specs, off).class()}
}

// modeChanged is a trigger to the states its options' key lists (the
// mode changed triggers).
func modeChanged(specs map[string]DomainSpec, key string, features int64) *entityTrigger {
	t := &entityTrigger{specs: specs, features: features, optionsRequired: true}
	t.options = func(e *Env) schema.Validator {
		return e.entityOptions(false, f(req(key), schema.All(schema.EnsureList, schema.NonEmpty, schema.ListOf(schema.Str))))
	}
	t.configure = func(_ *Env, o *pyval.Dict) *entityTrigger {
		l, _ := o.GetStr(key)
		modes := l.(*pyval.List).Items
		c := targetState(specs, modes...)
		c.features = features
		return c
	}
	return t
}

func withNotAll(t *entityTrigger) *entityTrigger {
	t.allEntities = true
	return t
}

func merge(ms ...map[string]*class) map[string]*class {
	out := map[string]*class{}
	for _, m := range ms {
		maps.Copy(out, m)
	}
	return out
}

// The alarm_control_panel features.
const (
	alarmArmHome     = 1
	alarmArmAway     = 2
	alarmArmNight    = 4
	alarmArmVacation = 32
)

func requiredFeatures(domain, state string, features int64) *class {
	t := targetState(specsOf(domain), state)
	t.features = features
	return t.class()
}

// entityClasses are the entity trigger platforms: a nil class is one hago
// lacks.
func entityClasses() map[string]map[string]*class {
	door := map[string]string{"binary_sensor": "door", "cover": "door"}
	t := map[string]map[string]*class{
		"alarm_control_panel": {
			"armed": transition(specsOf("alarm_control_panel"),
				[]any{"arming", "disarmed", "disarming", "pending", "triggered"},
				[]any{"armed_away", "armed_custom_bypass", "armed_home", "armed_night", "armed_vacation"}).class(),
			"armed_away":     requiredFeatures("alarm_control_panel", "armed_away", alarmArmAway),
			"armed_home":     requiredFeatures("alarm_control_panel", "armed_home", alarmArmHome),
			"armed_night":    requiredFeatures("alarm_control_panel", "armed_night", alarmArmNight),
			"armed_vacation": requiredFeatures("alarm_control_panel", "armed_vacation", alarmArmVacation),
			"disarmed":       targetState(specsOf("alarm_control_panel"), "disarmed").class(),
			"triggered":      targetState(specsOf("alarm_control_panel"), "triggered").class(),
		},
		"battery": {
			"became_low":       withNotAll(targetState(deviceClassSpec("binary_sensor", "battery"), on)).class(),
			"no_longer_low":    withNotAll(targetState(deviceClassSpec("binary_sensor", "battery"), off)).class(),
			"started_charging": withNotAll(targetState(deviceClassSpec("binary_sensor", "battery_charging"), on)).class(),
			"stopped_charging": withNotAll(targetState(deviceClassSpec("binary_sensor", "battery_charging"), off)).class(),
		},
		"button": {"pressed": buttonPressed(), "held": buttonHeld(), "hold_ended": buttonHoldEnded()},
		"climate": {
			"hvac_mode_changed": climateHVACModeChanged(),
			"started_cooling":   targetState(attrSpec("climate", "hvac_action"), "cooling").class(),
			"started_drying":    targetState(attrSpec("climate", "hvac_action"), "drying").class(),
			"started_heating":   targetState(attrSpec("climate", "hvac_action"), "heating").class(),
			"turned_off":        targetState(specsOf("climate"), "off").class(),
			"turned_on": transition(specsOf("climate"), []any{"off"},
				[]any{"auto", "cool", "dry", "fan_only", "heat", "heat_cool"}).class(),
		},
		"counter": {
			"decremented":     counterStep(false),
			"incremented":     counterStep(true),
			"maximum_reached": counterAttr("maximum"),
			"minimum_reached": counterAttr("minimum"),
			"reset":           counterAttr("initial"),
		},
		"cover": merge(coverPair("awning_", map[string]string{"cover": "awning"}),
			coverPair("blind_", map[string]string{"cover": "blind"}),
			coverPair("curtain_", map[string]string{"cover": "curtain"}),
			coverPair("shade_", map[string]string{"cover": "shade"}),
			coverPair("shutter_", map[string]string{"cover": "shutter"})),
		"door":        coverPair("", door),
		"doorbell":    {"rang": doorbellRang()},
		"event":       {"received": eventReceived()},
		"fan":         onOff(specsOf("fan")),
		"garage_door": coverPair("", map[string]string{"binary_sensor": "garage_door", "cover": "garage"}),
		"gate":        coverPair("", map[string]string{"cover": "gate"}),
		"humidifier": merge(onOff(specsOf("humidifier")), map[string]*class{
			"mode_changed":        modeChanged(attrSpec("humidifier", "mode"), "mode", 1).class(),
			"started_drying":      targetState(attrSpec("humidifier", "action"), "drying").class(),
			"started_humidifying": targetState(attrSpec("humidifier", "action"), "humidifying").class(),
		}),
		"illuminance": merge(detectedCleared("light"), numericPair("", &condition.Numeric{Specs: deviceClassSpec("sensor", "illuminance"), ValidUnit: "lx"}, false)),
		"lawn_mower": {
			"returned_to_dock":  targetState(specsOf("lawn_mower"), "docked").class(),
			"errored":           targetState(specsOf("lawn_mower"), "error").class(),
			"paused_mowing":     targetState(specsOf("lawn_mower"), "paused").class(),
			"started_mowing":    targetState(specsOf("lawn_mower"), "mowing").class(),
			"started_returning": targetState(specsOf("lawn_mower"), "returning").class(),
			"became_idle":       targetState(specsOf("lawn_mower"), "idle").class(),
		},
		"light": merge(onOff(specsOf("light")), numericPair("brightness_", &condition.Numeric{Specs: attrSpec("light", "brightness"),
			ValidUnit: "%", Scale: condition.BrightnessPercent}, false)),
		"lock": {
			"jammed":   targetState(specsOf("lock"), "jammed").class(),
			"locked":   targetState(specsOf("lock"), "locked").class(),
			"opened":   targetState(specsOf("lock"), "open").class(),
			"unlocked": targetState(specsOf("lock"), "unlocked").class(),
		},
		"moisture":  merge(detectedCleared("moisture"), numericPair("", &condition.Numeric{Specs: deviceClassSpec("sensor", "moisture"), ValidUnit: "%"}, false)),
		"motion":    detectedCleared("motion"),
		"occupancy": detectedCleared("occupancy"),
		"scene":     {"activated": stateless(specsOf("scene")).class()},
		"schedule": {
			"block_started": scheduleBlockStarted().class(),
			"block_ended":   targetState(specsOf("schedule"), off).class(),
		},
		"select": {"selection_changed": (&entityTrigger{specs: specsOf("select", "input_select"), noBehavior: true}).class()},
		"siren":  onOff(specsOf("siren")),
		"switch": onOff(specsOf("switch", "input_boolean")),
		"text":   {"changed": (&entityTrigger{specs: specsOf("text", "input_text"), noBehavior: true}).class()},
		"timer": {
			"cancelled":              targetState(attrSpec("timer", "last_transition"), "cancelled").class(),
			"finished":               targetState(attrSpec("timer", "last_transition"), "finished").class(),
			"paused":                 targetState(attrSpec("timer", "last_transition"), "paused").class(),
			"restarted":              targetState(attrSpec("timer", "last_transition"), "restarted").class(),
			"started":                targetState(attrSpec("timer", "last_transition"), "started").class(),
			"remaining_time_reached": timerRemainingTimeReached(),
		},
		"update": {"became_available": targetState(specsOf("update"), on).class()},
		"vacuum": {
			"returned_to_dock":  targetState(specsOf("vacuum"), "docked").class(),
			"errored":           targetState(specsOf("vacuum"), "error").class(),
			"paused_cleaning":   targetState(specsOf("vacuum"), "paused").class(),
			"started_cleaning":  targetState(specsOf("vacuum"), "cleaning").class(),
			"started_returning": targetState(specsOf("vacuum"), "returning").class(),
		},
		"valve": {
			"closed": transition(attrSpec("valve", "is_closed"), []any{false}, []any{true}).class(),
			"opened": transition(attrSpec("valve", "is_closed"), []any{true}, []any{false}).class(),
		},
		"vibration": detectedCleared("vibration"),
		"water_heater": {
			"operation_mode_changed": modeChanged(specsOf("water_heater"), "operation_mode", 0).class(),
			"turned_off":             targetState(specsOf("water_heater"), off).class(),
			"turned_on":              origin(specsOf("water_heater"), off).class(),
		},
		"window":      coverPair("", binaryAndCover("window")),
		"humidity":    numericPair("", &condition.Numeric{Specs: condition.HumiditySpecs(), ValidUnit: "%", RequireAttr: true}, false),
		"temperature": numericPair("", condition.TemperatureNumeric(condition.TemperatureSpecs()), false),
		"power":       numericPair("", condition.PowerNumeric(), false),
	}
	maps.Copy(t["battery"], numericPair("level_", &condition.Numeric{Specs: deviceClassSpec("sensor", "battery"), ValidUnit: "%"}, true))
	maps.Copy(t["climate"], numericPair("target_humidity_", &condition.Numeric{Specs: attrSpec("climate", "humidity"),
		ValidUnit: "%", RequireAttr: true}, false))
	maps.Copy(t["climate"], numericPair("target_temperature_", condition.TemperatureNumeric(attrSpec("climate", "temperature")), false))
	maps.Copy(t["water_heater"], numericPair("target_temperature_", condition.TemperatureNumeric(attrSpec("water_heater", "temperature")), false))
	return t
}

// eventReceived is EventReceivedTrigger.
func eventReceived() *class {
	t := stateless(specsOf("event"))
	t.optionsRequired = true
	t.options = func(e *Env) schema.Validator {
		return e.entityOptions(true, f(req("event_type"), schema.All(schema.EnsureList, schema.NonEmpty, schema.ListOf(schema.String))))
	}
	t.configure = func(_ *Env, o *pyval.Dict) *entityTrigger {
		l, _ := o.GetStr("event_type")
		types := l.(*pyval.List).Items
		c := stateless(specsOf("event"))
		c.validState = func(st *core.State) bool {
			v, _ := st.Attributes.GetStr("event_type")
			return inValues(v, types)
		}
		return c
	}
	return t.class()
}

// scheduleBlockStarted is ScheduleBackToBackTrigger.
func scheduleBlockStarted() *entityTrigger {
	specs := specsOf("schedule")
	return &entityTrigger{specs: specs,
		validState: func(st *core.State) bool { return st.State == on },
		validTransition: func(from, to *core.State) bool {
			a, _ := from.Attributes.GetStr("next_event")
			b, _ := to.Attributes.GetStr("next_event")
			return (from.State == off || from.State == on) && !pyval.Equal(a, b)
		},
	}
}

const buttonHoldTimeout = 30 * time.Second

var (
	buttonPressedEventTypes = []string{"single_press", "press_end", "press_start"}
	buttonHeldEventTypes    = []string{"long_press_start", "long_press_end"}
)

func eventTypesList(st *core.State) []string {
	v, ok := st.Attributes.GetStr("event_types")
	if !ok || v == nil {
		return nil
	}
	var items []any
	switch x := v.(type) {
	case *pyval.List:
		items = x.Items
	case pyval.Tuple:
		items = x
	default:
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := pyval.AsStr(it); ok {
			out = append(out, s)
		}
	}
	return out
}

func firstDeclaredEventType(declared, candidates []string) (string, bool) {
	for _, c := range candidates {
		if slices.Contains(declared, c) {
			return c, true
		}
	}
	return "", false
}

func buttonPressed() *class {
	t := stateless(map[string]DomainSpec{
		"button":       {},
		"input_button": {},
		"event":        {DeviceClass: "button"},
	})
	t.options = func(e *Env) schema.Validator {
		return e.entityOptions(true, f(schema.Default("press_count", int64(1)),
			schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(1)}))))
	}
	t.configure = func(_ *Env, options *pyval.Dict) *entityTrigger {
		pressCount := int64(1)
		if v, ok := options.GetStr("press_count"); ok {
			if n, ok := v.(int64); ok {
				pressCount = n
			}
		}
		eventTypes := buttonPressedEventTypes
		if pressCount != 1 {
			eventTypes = []string{"multi_press"}
		}
		cp := *t
		cp.validState = func(st *core.State) bool {
			if st.Domain != "event" {
				return pressCount == 1
			}
			pressed, ok := firstDeclaredEventType(eventTypesList(st), eventTypes)
			if !ok {
				return false
			}
			v, _ := st.Attributes.GetStr("event_type")
			if !pyval.Equal(v, pressed) {
				return false
			}
			if pressCount == 1 {
				return true
			}
			pc, _ := st.Attributes.GetStr("press_count")
			return pyval.Equal(pc, pressCount)
		}
		return &cp
	}
	return t.class()
}

func buttonHoldEnded() *class {
	t := stateless(map[string]DomainSpec{"event": {DeviceClass: "button"}})
	t.validState = func(st *core.State) bool {
		declared := eventTypesList(st)
		if !slices.Contains(declared, "long_press_start") || !slices.Contains(declared, "long_press_end") {
			return false
		}
		v, _ := st.Attributes.GetStr("event_type")
		return pyval.Equal(v, "long_press_end")
	}
	return t.class()
}

func buttonHeld() *class {
	specs := map[string]DomainSpec{"event": {DeviceClass: "button"}}
	intervalRange := schema.All(schema.TimePeriod, schema.Range(schema.RangeOpts{
		Min: pyval.TimeDelta{}, MinExcluded: true,
		Max: pyval.NewTimeDelta(0, 30, 0), MaxExcluded: true,
	}))
	return &class{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return entitySchema(e.entityOptions(true, f(opt("interval"), intervalRange)), false)(e, config)
		},
		attachTarget: func(e *Env, options, target *pyval.Dict, run Runner, _ *Info) (func(), error) {
			m, err := e.manager()
			if err != nil {
				return nil, err
			}
			var interval time.Duration
			if v, ok := options.GetStr("interval"); ok && v != nil {
				if td, ok := v.(pyval.TimeDelta); ok {
					interval = td.Duration()
				}
			}
			var mu sync.Mutex
			var closed bool
			pending := map[string]*pendingTimer{}
			cancelRepeat := func(id string) {
				if p, ok := pending[id]; ok {
					delete(pending, id)
					p.cancel()
				}
			}
			var update entity.TargetUpdateFunc
			if interval > 0 {
				update = func(_, removed entity.IDSet, _ map[string]*core.State) {
					mu.Lock()
					defer mu.Unlock()
					for id := range removed {
						cancelRepeat(id)
					}
				}
			}
			listener := func(data *entity.TargetStateChanged) {
				ev := data.Event
				id := data.EntityID
				from, to := stateOf(ev.Data, "old_state"), stateOf(ev.Data, "new_state")
				if from != nil && to != nil && from.State == to.State {
					return
				}
				mu.Lock()
				cancelRepeat(id)
				mu.Unlock()
				if from == nil || to == nil || excluded(to.State, excludedStates) {
					return
				}
				declared := eventTypesList(to)
				heldType, ok := firstDeclaredEventType(declared, buttonHeldEventTypes)
				if !ok {
					return
				}
				evType, _ := to.Attributes.GetStr("event_type")
				if !pyval.Equal(evType, heldType) || from.State == entity.StateUnavailable {
					return
				}
				callAction := func(repeatCount int) {
					desc := "state of " + id
					if repeatCount > 0 {
						desc = "hold of " + id
					}
					run(pyval.DictOf("entity_id", id, "from_state", from, "to_state", to,
						"repeat_count", int64(repeatCount)), desc, ev.Context)
				}
				heldSince := e.Hass.Clock.Now()
				heldFor := func() time.Duration { return e.Hass.Clock.Now().Sub(heldSince) }
				var scheduleRepeat func(int)
				scheduleRepeat = func(repeatCount int) {
					if heldFor()+interval >= buttonHoldTimeout {
						return
					}
					p := &pendingTimer{}
					pending[id] = p
					p.cancel = e.Hass.CallLater(interval, func(time.Time) {
						mu.Lock()
						if closed || pending[id] != p {
							mu.Unlock()
							return
						}
						delete(pending, id)
						if heldFor() >= buttonHoldTimeout {
							mu.Unlock()
							return
						}
						scheduleRepeat(repeatCount + 1)
						mu.Unlock()
						callAction(repeatCount)
					})
				}
				canRepeat := interval > 0 && slices.Contains(declared, "long_press_start") && slices.Contains(declared, "long_press_end")
				if canRepeat {
					mu.Lock()
					if !closed {
						scheduleRepeat(1)
					}
					mu.Unlock()
				}
				callAction(0)
			}
			filter := func(ids entity.IDSet) entity.IDSet {
				return condition.FilterByDomainSpecs(m, specs, ids)
			}
			unsub, err := m.TrackTarget(target, listener, filter, update, true)
			if err != nil {
				return nil, err
			}
			return func() {
				unsub()
				mu.Lock()
				closed = true
				for k := range pending {
					cancelRepeat(k)
				}
				mu.Unlock()
			}, nil
		},
	}
}

func doorbellRang() *class {
	t := stateless(map[string]DomainSpec{"event": {DeviceClass: "doorbell"}})
	t.validState = func(st *core.State) bool {
		v, _ := st.Attributes.GetStr("event_type")
		return pyval.Equal(v, "ring")
	}
	return t.class()
}

func climateHVACModeChanged() *class {
	specs := specsOf("climate")
	t := &entityTrigger{
		specs:           specs,
		optionsRequired: true,
		options: func(e *Env) schema.Validator {
			return e.entityOptions(false, f(req("hvac_mode"), schema.All(schema.EnsureList, schema.NonEmpty,
				schema.ListOf(schema.CoerceStrEnum("HVACMode", nil, climate.HVACModes...)))))
		},
		configure: func(_ *Env, o *pyval.Dict) *entityTrigger {
			l, _ := o.GetStr("hvac_mode")
			modes := l.(*pyval.List).Items
			return &entityTrigger{
				specs:      specs,
				validState: func(st *core.State) bool { return inValues(st.State, modes) },
			}
		},
	}
	return t.class()
}

func counterStep(inc bool) *class {
	return (&entityTrigger{
		specs:      specsOf("counter"),
		noBehavior: true,
		validState: func(st *core.State) bool {
			_, ok := condition.ParseIntState(st.State)
			return ok
		},
		validTransition: func(from, to *core.State) bool {
			a, okA := condition.ParseIntState(from.State)
			b, okB := condition.ParseIntState(to.State)
			if !okA || !okB {
				return false
			}
			if inc {
				return a.Cmp(b) < 0
			}
			return a.Cmp(b) > 0
		},
	}).class()
}

func counterAttr(attr string) *class {
	return (&entityTrigger{
		specs: specsOf("counter"),
		validState: func(st *core.State) bool {
			v, ok := st.Attributes.GetStr(attr)
			if !ok || v == nil {
				return false
			}
			return st.State == pyval.Str(v)
		},
	}).class()
}

func timerRemainingTimeReached() *class {
	specs := specsOf("timer")
	return &class{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return entitySchema(e.entityOptions(true, f(req("remaining"), acv.PositiveTimePeriodDict)), true)(e, config)
		},
		attachTarget: func(e *Env, options, target *pyval.Dict, run Runner, _ *Info) (func(), error) {
			m, err := e.manager()
			if err != nil {
				return nil, err
			}
			rem, _ := options.GetStr("remaining")
			remTD := rem.(pyval.TimeDelta)
			remaining := remTD.Duration()
			var mu sync.Mutex
			var closed bool
			scheduled := map[string]*pendingTimer{}
			cancelTimer := func(id string) {
				if p, ok := scheduled[id]; ok {
					delete(scheduled, id)
					p.cancel()
				}
			}
			scheduleForState := func(id string, to *core.State, hctx *core.Context) {
				if to == nil || to.State != "active" {
					return
				}
				raw, ok := to.Attributes.GetStr("finishes_at")
				if !ok || raw == nil {
					return
				}
				s, ok := pyval.AsStr(raw)
				if !ok {
					return
				}
				finishesAt, ok := dtutil.ParseDatetime(s)
				if !ok {
					return
				}
				fireAt := finishesAt.Instant().Add(-remaining)
				if !fireAt.After(e.Hass.Clock.Now()) {
					return
				}
				mu.Lock()
				if closed {
					mu.Unlock()
					return
				}
				cancelTimer(id)
				p := &pendingTimer{}
				scheduled[id] = p
				p.cancel = e.Hass.TrackPointInUTCTime(fireAt, func(time.Time) {
					mu.Lock()
					if closed || scheduled[id] != p {
						mu.Unlock()
						return
					}
					delete(scheduled, id)
					mu.Unlock()
					run(pyval.DictOf("entity_id", id, "to_state", to, "remaining", remTD),
						"time remaining of "+id, hctx)
				})
				mu.Unlock()
			}
			listener := func(data *entity.TargetStateChanged) {
				id := data.EntityID
				to := stateOf(data.Event.Data, "new_state")
				mu.Lock()
				cancelTimer(id)
				mu.Unlock()
				scheduleForState(id, to, data.Event.Context)
			}
			update := func(added, removed entity.IDSet, states map[string]*core.State) {
				mu.Lock()
				for id := range removed {
					cancelTimer(id)
				}
				mu.Unlock()
				for id := range added {
					st := states[id]
					var hctx *core.Context
					if st != nil {
						hctx = st.Context
					}
					scheduleForState(id, st, hctx)
				}
			}
			filter := func(ids entity.IDSet) entity.IDSet {
				return condition.FilterByDomainSpecs(m, specs, ids)
			}
			unsub, err := m.TrackTarget(target, listener, filter, update, true)
			if err != nil {
				return nil, err
			}
			return func() {
				unsub()
				mu.Lock()
				closed = true
				for id := range scheduled {
					cancelTimer(id)
				}
				mu.Unlock()
			}, nil
		},
	}
}
