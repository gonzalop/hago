package trigger

// The entity trigger platforms (components/<domain>/trigger.py).

import (
	"maps"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/core"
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
		"button": {"pressed": nil, "held": nil, "hold_ended": nil},
		"climate": {
			"hvac_mode_changed": nil,
			"started_cooling":   targetState(attrSpec("climate", "hvac_action"), "cooling").class(),
			"started_drying":    targetState(attrSpec("climate", "hvac_action"), "drying").class(),
			"started_heating":   targetState(attrSpec("climate", "hvac_action"), "heating").class(),
			"turned_off":        targetState(specsOf("climate"), "off").class(),
			"turned_on": transition(specsOf("climate"), []any{"off"},
				[]any{"auto", "cool", "dry", "fan_only", "heat", "heat_cool"}).class(),
		},
		"counter": {"decremented": nil, "incremented": nil, "maximum_reached": nil, "minimum_reached": nil, "reset": nil},
		"cover": merge(coverPair("awning_", map[string]string{"cover": "awning"}),
			coverPair("blind_", map[string]string{"cover": "blind"}),
			coverPair("curtain_", map[string]string{"cover": "curtain"}),
			coverPair("shade_", map[string]string{"cover": "shade"}),
			coverPair("shutter_", map[string]string{"cover": "shutter"})),
		"door":        coverPair("", door),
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
			"remaining_time_reached": nil,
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
