// Package commandline implements Home Assistant's command_line integration
// (homeassistant/components/command_line): top-level command_line: YAML
// configuration for sensor, binary_sensor, switch, cover, and notify platforms,
// template argument rendering with shell-injection protection, JSON attributes
// extraction, polling, and command_line.reload.
//
// shortcut: deprecation repair issues for shell metacharacters in templated
// commands are not created in the issue registry; commands still execute via
// the same exec-vs-shell classification as HA.
// shortcut: legacy platform-level YAML (e.g. sensor: - platform: command_line)
// is removed in HA 2026.12 and is not supported here.
package commandline

import (
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Domain and default constants matching homeassistant/components/command_line.
const (
	Domain        = "command_line"
	ServiceReload = "reload"

	DefaultTimeout                  = 15
	DefaultSensorName               = "Command Sensor"
	DefaultBinarySensorName         = "Binary Command Sensor"
	DefaultPayloadOn                = "ON"
	DefaultPayloadOff               = "OFF"
	DefaultSensorScanInterval       = 60 * time.Second
	DefaultBinarySensorScanInterval = 60 * time.Second
	DefaultSwitchScanInterval       = 30 * time.Second
	DefaultCoverScanInterval        = 15 * time.Second
)

// HasConfig reports whether c has a command_line: section.
func HasConfig(c *config.Config) bool {
	if c == nil || c.Data == nil {
		return false
	}
	_, ok := c.Data.GetStr(Domain)
	return ok
}

func templateValidator(env *template.Env) schema.Validator {
	return func(v any) (any, error) {
		switch v.(type) {
		case nil:
			return nil, schema.Errorf("template value is None")
		case *pyval.List, *pyval.Dict:
			return nil, schema.Errorf("template value should be a string")
		}
		s := pyval.Str(v)
		if env != nil && template.IsTemplateString(s) {
			if _, err := env.Compile(s); err != nil {
				return nil, schema.Errorf("invalid template (" + template.AsError(err).Error() + ")")
			}
		}
		return s, nil
	}
}

func ensureListCSV(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return &pyval.List{}, nil
	case string:
		var out []any
		for part := range strings.SplitSeq(x, ",") {
			if t := strings.TrimSpace(part); t != "" {
				out = append(out, t)
			}
		}
		return &pyval.List{Items: out}, nil
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, item := range x.Items {
			s, err := schema.String(item)
			if err != nil {
				return nil, err
			}
			out[i] = s
		}
		return &pyval.List{Items: out}, nil
	default:
		s, err := schema.String(v)
		if err != nil {
			return nil, err
		}
		return &pyval.List{Items: []any{s}}, nil
	}
}

func positiveTimePeriod(v any) (any, error) {
	res, err := schema.TimePeriod(v)
	if err != nil {
		return nil, err
	}
	td, ok := res.(pyval.TimeDelta)
	if !ok {
		return nil, schema.Errorf("expected timedelta")
	}
	if td.Days < 0 || (td.Days == 0 && td.Seconds == 0 && td.Microseconds == 0) ||
		(td.Days == 0 && td.Seconds < 0) {
		return nil, schema.Errorf("time period should be positive")
	}
	return td, nil
}

func binarySensorSchema(env *template.Env) schema.Validator {
	tmpl := templateValidator(env)
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("command"), schema.String),
		schema.F(schema.Default("name", DefaultBinarySensorName), schema.String),
		schema.F(schema.Optional("json_attributes"), ensureListCSV),
		schema.F(schema.Optional("json_attributes_path"), schema.String),
		schema.F(schema.Optional("icon"), tmpl),
		schema.F(schema.Default("payload_off", DefaultPayloadOff), schema.String),
		schema.F(schema.Default("payload_on", DefaultPayloadOn), schema.String),
		schema.F(schema.Optional("device_class"), binarysensor.DeviceClassesSchema),
		schema.F(schema.Optional("value_template"), tmpl),
		schema.F(schema.Default("command_timeout", int64(DefaultTimeout)), schema.PositiveInt),
		schema.F(schema.Optional("unique_id"), schema.String),
		schema.F(schema.Default("scan_interval", pyval.TimeDelta{Seconds: int64(DefaultBinarySensorScanInterval / time.Second)}), positiveTimePeriod),
		schema.F(schema.Optional("availability"), tmpl),
	).Schema()
}

func coverSchema(env *template.Env) schema.Validator {
	tmpl := templateValidator(env)
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Default("command_close", "true"), schema.String),
		schema.F(schema.Default("command_open", "true"), schema.String),
		schema.F(schema.Optional("command_state"), schema.String),
		schema.F(schema.Default("command_stop", "true"), schema.String),
		schema.F(schema.Required("name"), schema.String),
		schema.F(schema.Optional("icon"), tmpl),
		schema.F(schema.Optional("value_template"), tmpl),
		schema.F(schema.Default("command_timeout", int64(DefaultTimeout)), schema.PositiveInt),
		schema.F(schema.Optional("device_class"), cover.DeviceClassesSchema),
		schema.F(schema.Optional("unique_id"), schema.String),
		schema.F(schema.Default("scan_interval", pyval.TimeDelta{Seconds: int64(DefaultCoverScanInterval / time.Second)}), positiveTimePeriod),
		schema.F(schema.Optional("availability"), tmpl),
	).Schema()
}

func notifySchema() schema.Validator {
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("command"), schema.String),
		schema.F(schema.Optional("name"), schema.String),
		schema.F(schema.Default("command_timeout", int64(DefaultTimeout)), schema.PositiveInt),
	).Schema()
}

func sensorSchema(env *template.Env) schema.Validator {
	tmpl := templateValidator(env)
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("command"), schema.String),
		schema.F(schema.Default("command_timeout", int64(DefaultTimeout)), schema.PositiveInt),
		schema.F(schema.Optional("json_attributes"), ensureListCSV),
		schema.F(schema.Optional("json_attributes_path"), schema.String),
		schema.F(schema.Default("name", DefaultSensorName), schema.String),
		schema.F(schema.Optional("icon"), tmpl),
		schema.F(schema.Optional("unit_of_measurement"), schema.String),
		schema.F(schema.Optional("value_template"), tmpl),
		schema.F(schema.Optional("unique_id"), schema.String),
		schema.F(schema.Optional("device_class"), sensor.DeviceClassesSchema),
		schema.F(schema.Optional("state_class"), sensor.StateClassesSchema),
		schema.F(schema.Default("scan_interval", pyval.TimeDelta{Seconds: int64(DefaultSensorScanInterval / time.Second)}), positiveTimePeriod),
		schema.F(schema.Optional("availability"), tmpl),
	).Schema()
}

func switchSchema(env *template.Env) schema.Validator {
	tmpl := templateValidator(env)
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Default("command_off", "true"), schema.String),
		schema.F(schema.Default("command_on", "true"), schema.String),
		schema.F(schema.Optional("command_state"), schema.String),
		schema.F(schema.Required("name"), schema.String),
		schema.F(schema.Optional("value_template"), tmpl),
		schema.F(schema.Optional("icon"), tmpl),
		schema.F(schema.Default("command_timeout", int64(DefaultTimeout)), schema.PositiveInt),
		schema.F(schema.Optional("unique_id"), schema.String),
		schema.F(schema.Default("scan_interval", pyval.TimeDelta{Seconds: int64(DefaultSwitchScanInterval / time.Second)}), positiveTimePeriod),
		schema.F(schema.Optional("availability"), tmpl),
	).Schema()
}

func combinedSchema(env *template.Env) schema.Validator {
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional(binarysensor.Domain), binarySensorSchema(env)),
		schema.F(schema.Optional(cover.Domain), coverSchema(env)),
		schema.F(schema.Optional(notify.Domain), notifySchema()),
		schema.F(schema.Optional(sensor.Domain), sensorSchema(env)),
		schema.F(schema.Optional(switchcomp.Domain), switchSchema(env)),
	).Schema()
}

// ConfigSchema mirrors command_line's CONFIG_SCHEMA.
func ConfigSchema(env *template.Env) schema.Validator {
	return schema.NewDict(schema.AllowExtra,
		schema.F(schema.Optional(Domain), schema.All(schema.EnsureList, schema.ListOf(combinedSchema(env)))),
	).Schema()
}

// Check validates the command_line: section for internal/checkconfig.
func Check(env *template.Env, c *config.Config) (any, error) {
	if c == nil || c.Data == nil {
		return nil, nil
	}
	v, err := ConfigSchema(env)(c.Data)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil, nil
	}
	sec, _ := d.GetStr(Domain)
	return sec, nil
}
