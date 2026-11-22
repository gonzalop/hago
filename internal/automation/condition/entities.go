package condition

// The entity condition platforms (components/<domain>/condition.py).

import (
	"maps"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	on  = "on"
	off = "off"
)

func specsOf(domains ...string) map[string]DomainSpec {
	out := map[string]DomainSpec{}
	for _, d := range domains {
		out[d] = DomainSpec{}
	}
	return out
}

func deviceClassSpec(domain, dc string) map[string]DomainSpec {
	return map[string]DomainSpec{domain: {DeviceClass: dc}}
}

func attrSpec(domain, attr string) map[string]DomainSpec {
	return map[string]DomainSpec{domain: {ValueSource: attr}}
}

func state(specs map[string]DomainSpec, states ...any) *platformCondition {
	return stateCondition(specs, states...).platform()
}

// coverCondition is CoverConditionBase with make_cover_is_open_condition /
// make_cover_is_closed_condition's domain specs.
func coverCondition(open bool, deviceClasses map[string]string) *platformCondition {
	specs := map[string]DomainSpec{}
	for domain, dc := range deviceClasses {
		if domain == "cover" {
			specs[domain] = DomainSpec{DeviceClass: dc, ValueSource: "is_closed", Target: !open}
			continue
		}
		target := off
		if open {
			target = on
		}
		specs[domain] = DomainSpec{DeviceClass: dc, Target: target}
	}
	return (&entityCondition{specs: specs, validState: func(st *core.State) bool {
		return pyval.Equal(trackedValue(specs, st), specs[st.Domain].Target)
	}}).platform()
}

func coverPair(prefix string, deviceClasses map[string]string) map[string]*platformCondition {
	return map[string]*platformCondition{
		prefix + "is_open":   coverCondition(true, deviceClasses),
		prefix + "is_closed": coverCondition(false, deviceClasses),
	}
}

func onOff(specs map[string]DomainSpec) map[string]*platformCondition {
	return map[string]*platformCondition{"is_on": state(specs, on), "is_off": state(specs, off)}
}

func detected(dc string) map[string]*platformCondition {
	specs := deviceClassSpec("binary_sensor", dc)
	return map[string]*platformCondition{"is_detected": state(specs, on), "is_not_detected": state(specs, off)}
}

func notAll(c *entityCondition) *platformCondition {
	c.allEntities = true
	return c.platform()
}

func requiredFeatures(domain, st string, features int64) *platformCondition {
	c := stateCondition(specsOf(domain), st)
	c.features = features
	return c.platform()
}

// listOption is a condition on the states its options' key lists.
func listOption(specs map[string]DomainSpec, key string, features int64, base func([]any) *entityCondition) *platformCondition {
	return listOptionSchema(specs, key, features, schema.Str, base)
}

func listOptionSchema(specs map[string]DomainSpec, key string, features int64, elem schema.Validator, base func([]any) *entityCondition) *platformCondition {
	c := &entityCondition{specs: specs, required: true, features: features,
		fields: []schema.Field{schema.F(schema.Required(key), schema.All(schema.EnsureList, schema.NonEmpty,
			schema.ListOf(elem)))}}
	c.configure = func(_ *core.Hass, o *pyval.Dict) *entityCondition {
		l, _ := o.GetStr(key)
		n := base(l.(*pyval.List).Items)
		n.features = features
		return n
	}
	return c.platform()
}

func merge(ms ...map[string]*platformCondition) map[string]*platformCondition {
	out := map[string]*platformCondition{}
	for _, m := range ms {
		maps.Copy(out, m)
	}
	return out
}

// entityPlatforms are the entity condition platforms: a nil condition is
// one hago lacks.
func entityPlatforms() map[string]map[string]*platformCondition {
	door := map[string]string{"binary_sensor": "door", "cover": "door"}
	alarm := specsOf("alarm_control_panel")
	hvac := attrSpec("climate", "hvac_action")
	humidifierAction := attrSpec("humidifier", "action")
	return map[string]map[string]*platformCondition{
		"alarm_control_panel": {
			"is_armed":          state(alarm, "armed_away", "armed_custom_bypass", "armed_home", "armed_night", "armed_vacation"),
			"is_armed_away":     requiredFeatures("alarm_control_panel", "armed_away", 2),
			"is_armed_home":     requiredFeatures("alarm_control_panel", "armed_home", 1),
			"is_armed_night":    requiredFeatures("alarm_control_panel", "armed_night", 4),
			"is_armed_vacation": requiredFeatures("alarm_control_panel", "armed_vacation", 32),
			"is_disarmed":       state(alarm, "disarmed"),
			"is_triggered":      state(alarm, "triggered"),
		},
		"battery": {
			"is_low":          notAll(stateCondition(deviceClassSpec("binary_sensor", "battery"), on)),
			"is_not_low":      notAll(stateCondition(deviceClassSpec("binary_sensor", "battery"), off)),
			"is_charging":     notAll(stateCondition(deviceClassSpec("binary_sensor", "battery_charging"), on)),
			"is_not_charging": notAll(stateCondition(deviceClassSpec("binary_sensor", "battery_charging"), off)),
			"is_level":        numericCondition(&Numeric{Specs: deviceClassSpec("sensor", "battery"), ValidUnit: "%"}, true),
		},
		"climate": {
			"is_hvac_mode": listOptionSchema(specsOf("climate"), "hvac_mode", 0,
				schema.CoerceStrEnum("HVACMode", nil, climate.HVACModes...),
				func(m []any) *entityCondition {
					return &entityCondition{specs: specsOf("climate"),
						validState: func(st *core.State) bool { return inValues(st.State, m) }}
				}),
			"is_off":                state(specsOf("climate"), "off"),
			"is_on":                 state(specsOf("climate"), "auto", "cool", "dry", "fan_only", "heat", "heat_cool"),
			"is_cooling":            state(hvac, "cooling"),
			"is_drying":             state(hvac, "drying"),
			"is_heating":            state(hvac, "heating"),
			"is_target_humidity":    numericCondition(&Numeric{Specs: attrSpec("climate", "humidity"), ValidUnit: "%", RequireAttr: true}, false),
			"is_target_temperature": numericCondition(TemperatureNumeric(attrSpec("climate", "temperature")), false),
		},
		"counter": {"is_value": numericCondition(&Numeric{Specs: specsOf("counter")}, false)},
		"cover": merge(coverPair("awning_", map[string]string{"cover": "awning"}),
			coverPair("blind_", map[string]string{"cover": "blind"}),
			coverPair("curtain_", map[string]string{"cover": "curtain"}),
			coverPair("shade_", map[string]string{"cover": "shade"}),
			coverPair("shutter_", map[string]string{"cover": "shutter"})),
		"door":        coverPair("", door),
		"fan":         onOff(specsOf("fan")),
		"garage_door": coverPair("", map[string]string{"binary_sensor": "garage_door", "cover": "garage"}),
		"gate":        coverPair("", map[string]string{"cover": "gate"}),
		"humidifier": merge(onOff(specsOf("humidifier")), map[string]*platformCondition{
			"is_drying":      state(humidifierAction, "drying"),
			"is_humidifying": state(humidifierAction, "humidifying"),
			"is_mode": listOption(attrSpec("humidifier", "mode"), "mode", 1, func(m []any) *entityCondition {
				return stateCondition(attrSpec("humidifier", "mode"), m...)
			}),
			"is_target_humidity": numericCondition(&Numeric{Specs: attrSpec("humidifier", "humidity"), ValidUnit: "%", RequireAttr: true}, false),
		}),
		"illuminance": merge(detected("light"), map[string]*platformCondition{
			"is_value": numericCondition(&Numeric{Specs: deviceClassSpec("sensor", "illuminance"), ValidUnit: "lx"}, false)}),
		"lawn_mower": {
			"is_docked":                state(specsOf("lawn_mower"), "docked"),
			"is_encountering_an_error": state(specsOf("lawn_mower"), "error"),
			"is_idle":                  state(specsOf("lawn_mower"), "idle"),
			"is_mowing":                state(specsOf("lawn_mower"), "mowing"),
			"is_paused":                state(specsOf("lawn_mower"), "paused"),
			"is_returning":             state(specsOf("lawn_mower"), "returning"),
		},
		"light": merge(onOff(specsOf("light")), map[string]*platformCondition{
			"is_brightness": numericCondition(&Numeric{Specs: attrSpec("light", "brightness"), ValidUnit: "%", Scale: BrightnessPercent}, false)}),
		"lock": {
			"is_jammed":   state(specsOf("lock"), "jammed"),
			"is_locked":   state(specsOf("lock"), "locked"),
			"is_open":     state(specsOf("lock"), "open"),
			"is_unlocked": state(specsOf("lock"), "unlocked"),
		},
		"moisture": merge(detected("moisture"), map[string]*platformCondition{
			"is_value": numericCondition(&Numeric{Specs: deviceClassSpec("sensor", "moisture"), ValidUnit: "%"}, false)}),
		"motion":    detected("motion"),
		"occupancy": detected("occupancy"),
		"schedule":  onOff(specsOf("schedule")),
		"select": {"is_option_selected": listOption(specsOf("select", "input_select"), "option", 0, func(o []any) *entityCondition {
			return stateCondition(specsOf("select", "input_select"), o...)
		})},
		"siren":  onOff(specsOf("siren")),
		"switch": onOff(specsOf("switch", "input_boolean")),
		"text":   {"is_equal_to": textIsEqualTo()},
		"timer": {
			"is_active": state(specsOf("timer"), "active"),
			"is_paused": state(specsOf("timer"), "paused"),
			"is_idle":   state(specsOf("timer"), "idle"),
		},
		"update": {"is_available": state(specsOf("update"), on), "is_not_available": state(specsOf("update"), off)},
		"vacuum": {
			"is_cleaning":              state(specsOf("vacuum"), "cleaning"),
			"is_docked":                state(specsOf("vacuum"), "docked"),
			"is_encountering_an_error": state(specsOf("vacuum"), "error"),
			"is_paused":                state(specsOf("vacuum"), "paused"),
			"is_returning":             state(specsOf("vacuum"), "returning"),
		},
		"valve": {
			"is_open":   state(attrSpec("valve", "is_closed"), false),
			"is_closed": state(attrSpec("valve", "is_closed"), true),
		},
		"vibration": detected("vibration"),
		"water_heater": {
			"is_off": state(specsOf("water_heater"), off),
			"is_on": (&entityCondition{specs: specsOf("water_heater"),
				validState: func(st *core.State) bool { return st.State != off }}).platform(),
			"is_operation_mode": listOption(specsOf("water_heater"), "operation_mode", 0, func(m []any) *entityCondition {
				return &entityCondition{specs: specsOf("water_heater"),
					validState: func(st *core.State) bool { return inValues(st.State, m) }}
			}),
			"is_target_temperature": numericCondition(TemperatureNumeric(attrSpec("water_heater", "temperature")), false),
		},
		"window":      coverPair("", map[string]string{"binary_sensor": "window", "cover": "window"}),
		"humidity":    {"is_value": numericCondition(&Numeric{Specs: HumiditySpecs(), ValidUnit: "%", RequireAttr: true}, false)},
		"temperature": {"is_value": numericCondition(TemperatureNumeric(TemperatureSpecs()), false)},
		"power":       {"is_value": numericCondition(PowerNumeric(), false)},
	}
}

// textIsEqualTo is TextIsEqualToCondition.
func textIsEqualTo() *platformCondition {
	specs := specsOf("text", "input_text")
	c := &entityCondition{specs: specs, required: true,
		fields: []schema.Field{schema.F(schema.Required("value"), schema.String)}}
	c.configure = func(_ *core.Hass, o *pyval.Dict) *entityCondition {
		v, _ := o.GetStr("value")
		return &entityCondition{specs: specs, lastChanged: true,
			validState: func(st *core.State) bool { return st.State == v }}
	}
	return c.platform()
}

func init() {
	maps.Copy(platforms, entityPlatforms())
}
