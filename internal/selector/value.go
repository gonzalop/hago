package selector

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchc "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Selector is a selector instance (helpers/selector.Selector): its type,
// its config through the type's CONFIG_SCHEMA, and the selection
// validator (__call__).
type Selector struct {
	Type   string
	Config *pyval.Dict
	value  schema.Validator
}

// New is selector(): config is {type: config}.
//
// shortcut: only the types the ported config flows use validate
// selections; another one is "Unknown selector type".
func New(config any) (*Selector, error) {
	v, err := Validate(config)
	if err != nil {
		return nil, err
	}
	k, cfg := v.(*pyval.Dict).At(0)
	typ := k.(string)
	mk, ok := values[typ]
	if !ok {
		return nil, schema.Errorf("Unknown selector type " + typ + " found")
	}
	c := cfg.(*pyval.Dict)
	return &Selector{Type: typ, Config: c, value: mk(c)}, nil
}

// Must is New for configs known to be valid.
func Must(typ string, config *pyval.Dict) *Selector {
	if config == nil {
		config = pyval.NewDict()
	}
	s, err := New(pyval.DictOf(typ, config))
	if err != nil {
		panic(err)
	}
	return s
}

// Validate validates a selection.
func (s *Selector) Validate(v any) (any, error) { return s.value(v) }

// Serialize is Selector.serialize: {"selector": {type: config}}.
func (s *Selector) Serialize() *pyval.Dict {
	return pyval.DictOf("selector", pyval.DictOf(s.Type, s.Config))
}

// single applies item to a selection, or to each item of a list when
// multiple is set (a comprehension: errors carry no index).
func single(multiple bool, item schema.Validator) schema.Validator {
	if !multiple {
		return item
	}
	return func(v any) (any, error) {
		l, ok := v.(*pyval.List)
		if !ok {
			return nil, schema.Errorf("Value should be a list")
		}
		out := pyval.NewList()
		for _, x := range l.Items {
			y, err := item(x)
			if err != nil {
				return nil, err
			}
			out.Items = append(out.Items, y)
		}
		return out, nil
	}
}

func strings2any(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

func listStrings(v any) []any {
	if l, ok := v.(*pyval.List); ok {
		return l.Items
	}
	if v == nil {
		return nil
	}
	return []any{v}
}

// deviceClasses are the device class enums of DeviceClassSelector's
// SUPPORTED_PLATFORMS, in enum order.
var deviceClasses = map[string][]string{
	"binary_sensor": binarysensor.DeviceClasses,
	"button":        button.DeviceClasses,
	"cover":         cover.DeviceClasses,
	"event":         {"doorbell", "button", "motion"},
	"humidifier":    {"humidifier", "dehumidifier"},
	"infrared":      {"emitter", "receiver"},
	"media_player":  {"tv", "speaker", "receiver", "projector"},
	"number":        number.DeviceClasses,
	"sensor":        sensor.DeviceClasses,
	"switch":        switchc.DeviceClasses,
	"update":        {"firmware"},
	"valve":         {"water", "gas"},
}

var fakeUUID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// entityIDOrUUID is cv.entity_id_or_uuid.
func entityIDOrUUID(v any) (any, error) {
	if id, err := entityID(v); err == nil {
		return id, nil
	}
	if s, ok := v.(string); ok && fakeUUID.MatchString(s) {
		return s, nil
	}
	return nil, schema.Errorf("Entity " + pyval.Str(v) + " is neither a valid entity ID nor a valid UUID")
}

// parseUUID is uuid.UUID(hex)'s parsing.
//
// shortcut: int()'s sign, underscores and spaces are not accepted.
func parseUUID(s string) error {
	h := strings.ReplaceAll(strings.ReplaceAll(s, "urn:", ""), "uuid:", "")
	h = strings.ReplaceAll(strings.Trim(h, "{}"), "-", "")
	if len(h) != 32 {
		return schema.Errorf("not a valid value: badly formed hexadecimal UUID string")
	}
	if _, err := strconv.ParseUint(h[:16], 16, 64); err == nil {
		if _, err := strconv.ParseUint(h[16:], 16, 64); err == nil {
			return nil
		}
	}
	return schema.Errorf("not a valid value: invalid literal for int() with base 16: " + pyval.Repr(h))
}

// unitsSet is _units_set: the units allowed for any of keys, false when
// one of them does not limit the units.
func unitsSet(table map[string][]*string, keys []any) ([]any, bool) {
	var out []any
	seen := map[any]bool{}
	for _, k := range keys {
		s, _ := k.(string)
		us, ok := table[s]
		if !ok {
			if !sensor.NonNumericDeviceClasses[s] {
				return nil, false
			}
			us = []*string{nil}
		}
		for _, u := range us {
			var x any
			if u != nil {
				x = *u
			}
			if !seen[x] {
				seen[x] = true
				out = append(out, x)
			}
		}
	}
	return out, true
}

func intersect(a, b []any) []any {
	var out []any
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// values are the selection validators (Selector.__call__) by type.
var values = map[string]func(cfg *pyval.Dict) schema.Validator{
	"action": func(*pyval.Dict) schema.Validator { return func(v any) (any, error) { return v, nil } },
	"automation_behavior": func(cfg *pyval.Dict) schema.Validator {
		allowed := []any{"all", "any"}
		if mode, _ := cfg.Value("mode").(string); mode == "trigger" {
			allowed = []any{"first", "all", "each"}
		}
		return schema.All(schema.Str, schema.In(allowed...))
	},
	"boolean": func(*pyval.Dict) schema.Validator {
		return func(v any) (any, error) { return pyval.Truthy(v), nil }
	},
	"constant": func(cfg *pyval.Dict) schema.Validator {
		want := cfg.Value("value")
		lit := schema.Literal(want)
		return func(v any) (any, error) {
			if _, err := lit(v); err != nil {
				return nil, err
			}
			return want, nil
		}
	},
	"device": func(cfg *pyval.Dict) schema.Validator { return single(cfg.BoolOr("multiple", false), schema.Str) },
	"device_class": func(cfg *pyval.Dict) schema.Validator {
		in := schema.In(strings2any(deviceClasses[cfg.Value("domain").(string)])...)
		return single(cfg.BoolOr("multiple", false), schema.All(schema.Str, in))
	},
	"duration": func(cfg *pyval.Dict) schema.Validator {
		mode, ok := cfg.Value("mode").(string)
		negative := (ok && mode != "positive") || cfg.BoolOr("allow_negative", false)
		return func(v any) (any, error) {
			td, err := schema.TimePeriodDict(v)
			if err != nil {
				return nil, err
			}
			if d := td.(pyval.TimeDelta); !negative && (d.Days < 0 || d.Seconds < 0 || d.Microseconds < 0) {
				return nil, schema.Errorf("Time period should be positive")
			}
			return v, nil
		}
	},
	"attribute": func(*pyval.Dict) schema.Validator {
		return schema.Str
	},
	"time": func(*pyval.Dict) schema.Validator {
		return func(v any) (any, error) {
			if _, err := schema.Time(v); err != nil {
				return nil, err
			}
			return v, nil
		}
	},
	"entity": func(cfg *pyval.Dict) schema.Validator {
		domains := listStrings(cfg.Value("domain"))
		var include, exclude schema.Validator
		if l := listStrings(cfg.Value("include_entities")); len(l) > 0 {
			include = schema.In(l...)
		}
		if l := listStrings(cfg.Value("exclude_entities")); len(l) > 0 {
			exclude = schema.NotIn(l...)
		}
		validate := func(v any) (any, error) {
			x, err := entityIDOrUUID(v)
			if err != nil {
				return nil, err
			}
			id := x.(string)
			if !core.ValidEntityID(id) {
				return id, nil
			}
			if len(domains) > 0 {
				domain, _, _ := strings.Cut(id, ".")
				found := false
				for _, d := range domains {
					found = found || d == domain
				}
				if !found {
					return nil, schema.Errorf("Entity " + id + " belongs to domain " + domain + ", expected " + pyval.Repr(pyval.NewList(domains...)))
				}
			}
			for _, f := range []schema.Validator{include, exclude} {
				if f != nil {
					if _, err := f(id); err != nil {
						return nil, err
					}
				}
			}
			return id, nil
		}
		if !cfg.BoolOr("multiple", false) {
			return validate
		}
		list := schema.ListOf(validate)
		return func(v any) (any, error) {
			if _, ok := v.(*pyval.List); !ok {
				return nil, schema.Errorf("Value should be a list")
			}
			return list(v)
		}
	},
	"file": func(*pyval.Dict) schema.Validator {
		return func(v any) (any, error) {
			s, ok := v.(string)
			if !ok {
				return nil, schema.Errorf("Value should be a string")
			}
			if err := parseUUID(s); err != nil {
				return nil, err
			}
			return s, nil
		}
	},
	"number": func(cfg *pyval.Dict) schema.Validator {
		lo, hasLo := cfg.GetStr("min")
		hi, hasHi := cfg.GetStr("max")
		return func(v any) (any, error) {
			x, err := schema.CoerceFloat(v)
			if err != nil {
				return nil, err
			}
			if hasLo && x.(float64) < lo.(float64) {
				return nil, schema.Errorf("Value " + pyval.Repr(x) + " is too small")
			}
			if hasHi && x.(float64) > hi.(float64) {
				return nil, schema.Errorf("Value " + pyval.Repr(x) + " is too large")
			}
			return x, nil
		}
	},
	"numeric_threshold": NumericThreshold,
	"select": func(cfg *pyval.Dict) schema.Validator {
		var options []any
		for _, o := range listStrings(cfg.Value("options")) {
			if d, ok := o.(*pyval.Dict); ok {
				o = d.Value("value")
			}
			options = append(options, o)
		}
		parent := schema.In(options...)
		if cfg.BoolOr("custom_value", false) {
			parent = schema.Any(parent, schema.Str)
		}
		return single(cfg.BoolOr("multiple", false), schema.All(schema.Str, parent))
	},
	"state_class": func(cfg *pyval.Dict) schema.Validator {
		filter, has := cfg.GetStr("state_classes")
		var valid []any
		for _, sc := range sensor.StateClasses {
			if in, _ := pyval.Contains(filter, sc); !has || in {
				valid = append(valid, sc)
			}
		}
		return single(cfg.BoolOr("multiple", false), schema.All(schema.Str, schema.In(valid...)))
	},
	"template": func(*pyval.Dict) schema.Validator {
		return func(v any) (any, error) { // cv.template
			switch v.(type) {
			case nil:
				return nil, schema.Errorf("template value is None")
			case *pyval.List, *pyval.Dict:
				return nil, schema.Errorf("template value should be a string")
			}
			src := pyval.Str(v)
			if template.IsTemplateString(src) {
				if _, err := template.Parse(src); err != nil {
					return nil, schema.Errorf("invalid template (" + template.AsError(err).Error() + ")")
				}
			}
			return src, nil
		}
	},
	"text": func(cfg *pyval.Dict) schema.Validator { return single(cfg.BoolOr("multiple", false), schema.Str) },
	"location": func(*pyval.Dict) schema.Validator {
		return schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("latitude"), schema.CoerceFloat),
			schema.F(schema.Required("longitude"), schema.CoerceFloat),
			schema.F(schema.Optional("radius"), schema.CoerceFloat),
		).Validate
	},
	"unit_of_measurement": func(cfg *pyval.Dict) schema.Validator {
		var valid []any
		limited := false
		if dcs := listStrings(cfg.Value("device_classes")); len(dcs) > 0 {
			valid, limited = unitsSet(sensor.DeviceClassUnits, dcs)
		}
		if scs := listStrings(cfg.Value("state_classes")); len(scs) > 0 {
			if us, ok := unitsSet(sensor.StateClassUnits, scs); ok {
				if limited {
					valid = intersect(valid, us)
				} else {
					valid, limited = us, true
				}
			}
		}
		if !limited {
			return func(v any) (any, error) {
				if _, ok := v.(string); ok || v == nil {
					return v, nil
				}
				return nil, schema.Errorf("expected None or str")
			}
		}
		return schema.In(valid...)
	},
}
