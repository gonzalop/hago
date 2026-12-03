// Package selector is helpers/selector: the selectors' config schemas,
// which fill in the defaults services.yaml leaves out, and selector
// instances that validate selections in config flow forms.
//
// shortcut: only the selectors hago's embedded services.yaml files and the
// ported config flows use are ported; another one is "Unknown selector
// type", and the services golden test fails when an embedded file needs it.
package selector

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/components/lawnmower"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/components/waterheater"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Validate is validate_selector: {type: config} with the config through
// the type's CONFIG_SCHEMA.
func Validate(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, schema.Errorf("Expected a dictionary")
	}
	if d.Len() != 1 {
		keys := make([]string, d.Len())
		for i := range d.Len() {
			k, _ := d.At(i)
			keys[i] = pyval.Str(k)
		}
		return nil, schema.Errorf("Only one type can be specified. Found " + strings.Join(keys, ", "))
	}
	k, cfg := d.At(0)
	typ, _ := k.(string)
	s, ok := selectors[typ]
	if !ok {
		return nil, schema.Errorf(fmt.Sprintf("Unknown selector type %s found", pyval.Str(k)))
	}
	out, err := s(cfg)
	if err != nil {
		return nil, err
	}
	return pyval.DictOf(typ, out), nil
}

// Target is TargetSelector.CONFIG_SCHEMA.
var Target schema.Validator

var selectors map[string]schema.Validator

// configSchema is make_selector_config_schema: None is {}, and read_only
// is allowed.
func configSchema(fields ...schema.Field) schema.Validator {
	d := schema.NewDict(schema.PreventExtra, append([]schema.Field{schema.F(schema.Optional("read_only"), schema.Bool)}, fields...)...)
	return func(v any) (any, error) {
		if v == nil {
			v = pyval.NewDict()
		}
		return d.Validate(v)
	}
}

// enums are the base component enums filters name as
// <domain>.<enum>.<member>: member name to value.
var enums = map[string]map[string]any{
	"alarm_control_panel.AlarmControlPanelEntityFeature": {
		"ARM_HOME":          alarmcontrolpanel.FeatureArmHome,
		"ARM_AWAY":          alarmcontrolpanel.FeatureArmAway,
		"ARM_NIGHT":         alarmcontrolpanel.FeatureArmNight,
		"TRIGGER":           alarmcontrolpanel.FeatureTrigger,
		"ARM_CUSTOM_BYPASS": alarmcontrolpanel.FeatureArmCustomBypass,
		"ARM_VACATION":      alarmcontrolpanel.FeatureArmVacation,
	},
	// calendar.Feature* (calendar imports wsapi, which imports this package).
	"calendar.CalendarEntityFeature": {"CREATE_EVENT": int64(1), "DELETE_EVENT": int64(2), "UPDATE_EVENT": int64(4)},
	// camera.FeatureOnOff and FeatureStream (camera imports wsapi, which
	// imports this package).
	"camera.CameraEntityFeature": {"ON_OFF": int64(1), "STREAM": int64(2)},
	"climate.ClimateEntityFeature": {"TARGET_TEMPERATURE": climate.FeatureTargetTemperature,
		"TARGET_TEMPERATURE_RANGE": climate.FeatureTargetTemperatureRange, "TARGET_HUMIDITY": climate.FeatureTargetHumidity,
		"FAN_MODE": climate.FeatureFanMode, "PRESET_MODE": climate.FeaturePresetMode, "SWING_MODE": climate.FeatureSwingMode,
		"TURN_OFF": climate.FeatureTurnOff, "TURN_ON": climate.FeatureTurnOn,
		"SWING_HORIZONTAL_MODE": climate.FeatureSwingHorizontalMode},
	"cover.CoverEntityFeature": {"OPEN": cover.FeatureOpen, "CLOSE": cover.FeatureClose,
		"SET_POSITION": cover.FeatureSetPosition, "STOP": cover.FeatureStop, "OPEN_TILT": cover.FeatureOpenTilt,
		"CLOSE_TILT": cover.FeatureCloseTilt, "STOP_TILT": cover.FeatureStopTilt,
		"SET_TILT_POSITION": cover.FeatureSetTiltPosition, "SPEED": cover.FeatureSpeed},
	"fan.FanEntityFeature": {"SET_SPEED": fan.FeatureSetSpeed, "OSCILLATE": fan.FeatureOscillate,
		"DIRECTION": fan.FeatureDirection, "PRESET_MODE": fan.FeaturePresetMode, "TURN_OFF": fan.FeatureTurnOff,
		"TURN_ON": fan.FeatureTurnOn},
	"humidifier.HumidifierEntityFeature": {"MODES": humidifier.FeatureModes},
	"lawn_mower.LawnMowerEntityFeature": {
		"START_MOWING": lawnmower.FeatureStartMowing,
		"PAUSE":        lawnmower.FeaturePause,
		"DOCK":         lawnmower.FeatureDock,
		"STOP":         lawnmower.FeatureStop,
	},
	"light.LightEntityFeature": {"EFFECT": int64(light.FeatureEffect), "FLASH": int64(light.FeatureFlash),
		"TRANSITION": int64(light.FeatureTransition)},
	"lock.LockEntityFeature":     {"OPEN": lock.FeatureOpen},
	"notify.NotifyEntityFeature": {"TITLE": notify.FeatureTitle},
	"siren.SirenEntityFeature": {"TURN_ON": siren.FeatureTurnOn, "TURN_OFF": siren.FeatureTurnOff,
		"TONES": siren.FeatureTones, "VOLUME_SET": siren.FeatureVolumeSet, "DURATION": siren.FeatureDuration},
	"update.UpdateEntityFeature": {"INSTALL": update.FeatureInstall, "SPECIFIC_VERSION": update.FeatureSpecificVersion,
		"PROGRESS": update.FeatureProgress, "BACKUP": update.FeatureBackup, "RELEASE_NOTES": update.FeatureReleaseNotes},
	// vacuum features (vacuum imports wsapi, which imports this package).
	"vacuum.VacuumEntityFeature": {
		"TURN_ON": int64(1), "TURN_OFF": int64(2),
		"PAUSE": int64(4), "STOP": int64(8),
		"RETURN_HOME": int64(16), "FAN_SPEED": int64(32),
		"STATUS": int64(128), "SEND_COMMAND": int64(256),
		"LOCATE": int64(512), "CLEAN_SPOT": int64(1024),
		"MAP": int64(2048), "STATE": int64(4096),
		"START": int64(8192), "CLEAN_AREA": int64(16384),
	},
	"valve.ValveEntityFeature": {"OPEN": valve.FeatureOpen, "CLOSE": valve.FeatureClose,
		"SET_POSITION": valve.FeatureSetPosition, "STOP": valve.FeatureStop},
	"water_heater.WaterHeaterEntityFeature": {
		"TARGET_TEMPERATURE": waterheater.FeatureTargetTemperature,
		"OPERATION_MODE":     waterheater.FeatureOperationMode,
		"AWAY_MODE":          waterheater.FeatureAwayMode,
		"ON_OFF":             waterheater.FeatureOnOff,
	},
	// weather features (weather imports wsapi, which imports this package).
	"weather.WeatherEntityFeature": {
		"FORECAST_DAILY":       int64(1),
		"FORECAST_HOURLY":      int64(2),
		"FORECAST_TWICE_DAILY": int64(4),
	},
	"light.ColorMode": func() map[string]any {
		m := map[string]any{}
		for v, name := range light.ColorModeNames {
			m[name] = v
		}
		return m
	}(),
}

// EnumValue resolves <domain>.<enum>.<member> to the member's value
// (service.py's _validate_option_or_feature); label names it in errors.
func EnumValue(label string) schema.Validator {
	return func(v any) (any, error) {
		s, _ := v.(string)
		parts := strings.SplitN(s, ".", 3)
		if len(parts) != 3 {
			return nil, schema.Errorf(fmt.Sprintf("Invalid %s '%s', expected <domain>.<enum>.<member>", label, s))
		}
		members, ok := enums[parts[0]+"."+parts[1]]
		if !ok {
			return nil, schema.Errorf(fmt.Sprintf("Unknown %s enum '%s.%s'", label, parts[0], parts[1]))
		}
		val, ok := members[parts[2]]
		if !ok {
			return nil, schema.Errorf(fmt.Sprintf("Unknown %s '%s.%s'", label, parts[1], parts[2]))
		}
		return val, nil
	}
}

// supportedFeatures is _validate_supported_features: the features' mask.
func supportedFeatures(v any) (any, error) {
	mask := int64(0)
	for _, f := range v.(*pyval.List).Items {
		s := pyval.Str(f)
		parts := strings.SplitN(s, ".", 3)
		if len(parts) != 3 {
			return nil, schema.Errorf("Invalid supported feature '" + s + "', expected <domain>.<enum>.<member>")
		}
		n, ok := enums[parts[0]+"."+parts[1]][parts[2]].(int64)
		if !ok {
			return nil, schema.Errorf("Unknown supported feature '" + s + "'")
		}
		mask |= n
	}
	return mask, nil
}

// platformIn is In(DeviceClassSelector.SUPPORTED_PLATFORMS), whose
// members are Platform enums.
//
// shortcut: no "did you mean" suggestion.
func platformIn(v any) (any, error) {
	if s, ok := v.(string); ok {
		if _, ok := deviceClasses[s]; ok {
			return s, nil
		}
	}
	names := make([]string, 0, len(deviceClasses))
	for k := range deviceClasses {
		names = append(names, k)
	}
	sort.Strings(names)
	for i, n := range names {
		names[i] = "<EntityPlatforms." + strings.ToUpper(n) + ": '" + n + "'>"
	}
	return nil, schema.Errorf("value must be one of [" + strings.Join(names, ", ") + "]")
}

// entityID is cv.entity_id.
func entityID(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	id := strings.ToLower(s.(string))
	if !core.ValidEntityID(id) {
		return nil, schema.Errorf("Entity ID " + pyval.Str(v) + " is an invalid entity ID")
	}
	return id, nil
}

func init() {
	opt, def, f := schema.Optional, schema.Default, schema.F
	strList := schema.All(schema.EnsureList, schema.ListOf(schema.Str))
	entityFilter := []schema.Field{
		f(opt("integration"), schema.Str),
		f(opt("domain"), strList),
		f(opt("device_class"), strList),
		f(opt("supported_features"), schema.ListOf(schema.All(strList, supportedFeatures))),
		f(opt("capabilities"), schema.KeyedBy(schema.Str, schema.ListOf(strList))),
		f(opt("unit_of_measurement"), strList),
	}
	deviceFilter := schema.NewDict(schema.PreventExtra,
		f(opt("integration"), schema.Str), f(opt("manufacturer"), schema.Str),
		f(opt("model"), schema.Str), f(opt("model_id"), schema.Str)).Validate
	entityWithDevice := schema.NewDict(schema.PreventExtra, append(entityFilter, f(opt("device"), deviceFilter))...).Validate
	enum := func(name string, values ...string) schema.Validator { return schema.CoerceEnum(name, values...) }

	entity := configSchema(
		f(opt("integration"), schema.Str), f(opt("domain"), strList), f(opt("device_class"), strList),
		f(opt("exclude_entities"), schema.ListOf(schema.Str)),
		f(opt("include_entities"), schema.ListOf(schema.Str)),
		f(def("multiple", false), schema.Boolean),
		f(def("reorder", false), schema.Boolean),
		f(opt("filter"), schema.All(schema.EnsureList, schema.ListOf(entityWithDevice))))
	number := configSchema(
		f(opt("min"), schema.CoerceFloat), f(opt("max"), schema.CoerceFloat),
		f(def("step", int64(1)), schema.Any(schema.Literal("any"),
			schema.All(schema.CoerceFloat, schema.Range(schema.RangeOpts{Min: 1e-3})))),
		f(opt("unit_of_measurement"), schema.Str),
		f(opt("mode"), enum("NumberSelectorMode", "box", "slider")),
		f(opt("translation_key"), schema.Str))
	selectOption := schema.NewDict(schema.PreventExtra,
		f(schema.Required("value"), schema.Str), f(schema.Required("label"), schema.Str)).Validate

	entityFilterSchema := schema.NewDict(schema.PreventExtra, entityFilter...).Validate
	withReorderCheck := func(s schema.Validator) schema.Validator {
		return func(v any) (any, error) {
			out, err := s(v)
			if err != nil {
				return nil, err
			}
			d := out.(*pyval.Dict)
			if r, _ := d.GetStr("reorder"); r == true {
				if m, _ := d.GetStr("multiple"); m != true {
					return nil, schema.Errorf("reorder can only be used when multiple is true")
				}
			}
			return d, nil
		}
	}
	area := configSchema(
		f(opt("entity"), schema.All(schema.EnsureList, schema.ListOf(entityFilterSchema))),
		f(opt("device"), schema.All(schema.EnsureList, schema.ListOf(deviceFilter))),
		f(def("multiple", false), schema.Boolean),
		f(def("reorder", false), schema.Boolean))

	selectors = map[string]schema.Validator{
		"area": withReorderCheck(area),
		"automation_behavior": configSchema(
			f(schema.Required("mode"), enum("AutomationBehaviorSelectorMode", "trigger", "condition")),
			f(opt("translation_key"), schema.String)),
		"boolean":   configSchema(),
		"color_rgb": configSchema(),
		"color_temp": configSchema(
			f(def("unit", "mired"), enum("ColorTempSelectorUnit", "kelvin", "mired")),
			f(opt("min"), schema.CoerceInt), f(opt("max"), schema.CoerceInt),
			f(opt("max_mireds"), schema.CoerceInt), f(opt("min_mireds"), schema.CoerceInt)),
		"config_entry": configSchema(f(opt("integration"), schema.Str)),
		"date":         configSchema(),
		"datetime":     configSchema(),
		"constant": configSchema(
			f(opt("label"), schema.Str), f(opt("translation_key"), schema.String),
			f(schema.Required("value"), schema.Msg(schema.Any(schema.Str, schema.Int, schema.Bool), "expected str or int or bool"))),
		"attribute": configSchema(
			f(schema.Required("entity_id"), entityID),
			f(opt("hide_attributes"), schema.ListOf(schema.Str))),
		"duration": schema.All(configSchema(
			f(opt("enable_day"), schema.Boolean),
			f(def("enable_second", true), schema.Boolean),
			f(opt("enable_millisecond"), schema.Boolean),
			f(opt("allow_negative"), schema.Boolean),
			f(opt("mode"), enum("DurationSelectorMode", "positive", "signed", "offset"))),
			func(v any) (any, error) { // _validate_duration_selector_mode
				d := v.(*pyval.Dict)
				neg, ok1 := d.GetStr("allow_negative")
				mode, ok2 := d.GetStr("mode")
				if ok1 && ok2 && (mode == "positive") == (neg == true) {
					return nil, schema.Errorf("allow_negative conflicts with mode " + pyval.Str(mode))
				}
				return d, nil
			}),
		"entity": withReorderCheck(entity),
		"number": func(v any) (any, error) { // validate_slider
			out, err := number(v)
			if err != nil {
				return nil, err
			}
			d := out.(*pyval.Dict)
			_, hasMin := d.GetStr("min")
			_, hasMax := d.GetStr("max")
			mode, ok := d.GetStr("mode")
			if !ok {
				mode = "box"
				if hasMin && hasMax {
					mode = "slider"
				}
				_ = d.Set("mode", mode)
			}
			if mode == "slider" && !(hasMin && hasMax) {
				return nil, schema.Errorf("min and max are required in slider mode")
			}
			return d, nil
		},
		"numeric_threshold": configSchema(
			f(schema.Required("mode"), enum("NumericThresholdMode", "crossed", "changed", "is")),
			f(opt("unit_of_measurement"), schema.ListOf(strOrNone)),
			f(opt("number"), number),
			f(opt("entity"), schema.All(schema.EnsureList, schema.ListOf(entityFilterSchema)))),
		"select": configSchema(
			f(schema.Required("options"), schema.Any(schema.ListOf(schema.Str), schema.ListOf(selectOption))),
			f(def("multiple", false), schema.Boolean),
			f(def("custom_value", false), schema.Boolean),
			f(opt("mode"), enum("SelectSelectorMode", "list", "dropdown")),
			f(opt("translation_key"), schema.String),
			f(def("sort", false), schema.Boolean)),
		"state": configSchema(
			f(opt("entity_id"), entityID),
			f(opt("hide_states"), schema.ListOf(schema.Str)),
			f(opt("attribute"), schema.Str),
			f(def("multiple", false), schema.Boolean)),
		"text": configSchema(
			f(def("multiline", false), schema.Bool),
			f(opt("prefix"), schema.Str), f(opt("suffix"), schema.Str),
			f(opt("type"), enum("TextSelectorType", "color", "date", "datetime-local", "email", "month",
				"number", "password", "search", "tel", "text", "time", "url", "week")),
			f(opt("autocomplete"), schema.Str),
			f(def("multiple", false), schema.Bool)),
		"icon":      configSchema(f(opt("placeholder"), schema.Str)),
		"statistic": configSchema(f(def("multiple", false), schema.Boolean)),
		"theme":     configSchema(f(def("include_default", false), schema.Boolean)),
		"time":      configSchema(),
	}
	selectors["object"] = configSchema(
		f(opt("fields"), schema.StrKeyed(schema.NewDict(schema.PreventExtra,
			f(schema.Required("selector"), Validate),
			f(opt("default"), nil),
			f(opt("required"), schema.Bool),
			f(opt("label"), schema.Str)).Validate)),
		f(def("multiple", false), schema.Bool),
		f(opt("label_field"), schema.Str),
		f(opt("description_field"), schema.Str),
		f(opt("translation_key"), schema.Str))
	selectors["action"] = configSchema()
	selectors["template"] = configSchema()
	selectors["file"] = configSchema(f(schema.Required("accept"), schema.Str))
	selectors["location"] = configSchema(
		f(opt("radius"), schema.Boolean),
		f(opt("icon"), schema.Str))
	selectors["device"] = configSchema(
		f(opt("integration"), schema.Str), f(opt("manufacturer"), schema.Str), f(opt("model"), schema.Str),
		f(opt("entity"), schema.All(schema.EnsureList, schema.ListOf(schema.NewDict(schema.PreventExtra, entityFilter...).Validate))),
		f(def("multiple", false), schema.Boolean),
		f(opt("filter"), schema.All(schema.EnsureList, schema.ListOf(deviceFilter))))
	selectors["device_class"] = configSchema(
		f(schema.Required("domain"), platformIn),
		f(def("multiple", false), schema.Boolean))
	inStates := schema.In(strings2any(sensor.StateClasses)...)
	selectors["state_class"] = configSchema(
		f(def("multiple", false), schema.Boolean),
		f(opt("state_classes"), schema.All(schema.EnsureList, schema.ListOf(schema.Str), schema.ListOf(inStates))))
	uom := configSchema(
		f(opt("device_classes"), schema.Any(schema.Literal(nil),
			schema.All(schema.EnsureList, schema.ListOf(schema.In(strings2any(sensor.DeviceClasses)...))))),
		f(opt("state_classes"), schema.Any(schema.Literal(nil), schema.All(schema.EnsureList, schema.ListOf(inStates)))),
		f(opt("context"), schema.NewDict(schema.PreventExtra,
			f(opt("filter_device_class"), schema.Str), f(opt("filter_state_class"), schema.Str)).Validate))
	selectors["unit_of_measurement"] = func(v any) (any, error) {
		out, err := uom(v)
		if err != nil {
			return nil, err
		}
		d := out.(*pyval.Dict)
		ctx, _ := d.GetStr("context")
		for _, p := range [][2]string{{"device_classes", "filter_device_class"}, {"state_classes", "filter_state_class"}} {
			if pyval.Truthy(d.Value(p[0])) && ctx != nil {
				if _, ok := ctx.(*pyval.Dict).GetStr(p[1]); ok {
					return nil, schema.Errorf("Context key " + p[1] + " can not be used with " + p[0])
				}
			}
		}
		return d, nil
	}
	Target = configSchema(
		f(opt("entity"), schema.All(schema.EnsureList, schema.ListOf(schema.NewDict(schema.PreventExtra, entityFilter...).Validate))),
		f(opt("device"), schema.All(schema.EnsureList, schema.ListOf(deviceFilter))),
		f(opt("primary_entities_only"), schema.Boolean))
	selectors["target"] = Target
}
