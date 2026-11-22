package trigger

import (
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// schemas are the platform TRIGGER_SCHEMAs bound to one set of validators.
type schemas struct {
	base                                  schema.Validator
	homeassistant, event, numericState    schema.Validator
	stateState, stateAttribute            schema.Validator
	time, timePattern, template, timeAtAt schema.Validator
	v                                     *cv.V
	// complete is models._TRIGGER_SCHEMA.
	complete schema.Validator

	mu    sync.Mutex
	extra map[string]schema.Validator
}

// extraSchema is a registered platform's TRIGGER_SCHEMA, built once.
func (s *schemas) extraSchema(domain string, build func(*cv.V) schema.Validator) schema.Validator {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.extra[domain]; ok {
		return v
	}
	if s.extra == nil {
		s.extra = map[string]schema.Validator{}
	}
	v := build(s.v)
	s.extra[domain] = v
	return v
}

var (
	f   = schema.F
	opt = schema.Optional
	req = schema.Required
)

func (e *Env) schemasFor(v *cv.V) *schemas {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s, ok := e.schemas[v]; ok {
		return s
	}
	if e.schemas == nil {
		e.schemas = map[*cv.V]*schemas{}
	}
	s := buildSchemas(v)
	e.schemas[v] = s
	return s
}

// extend is TRIGGER_BASE_SCHEMA.extend(fields).
func extend(v *cv.V, fields ...schema.Field) schema.Validator {
	all := make([]schema.Field, 0, len(v.TriggerBaseFields)+len(fields))
	byName := map[string]int{}
	for _, b := range v.TriggerBaseFields {
		byName[b.Key.Name] = len(all)
		all = append(all, b)
	}
	for _, x := range fields {
		if i, ok := byName[x.Key.Name]; ok {
			all[i] = x
			continue
		}
		all = append(all, x)
	}
	return schema.NewDict(schema.PreventExtra, all...).Validate
}

var weekdays = []any{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

func buildSchemas(v *cv.V) *schemas {
	s := &schemas{base: v.TriggerBase, v: v}
	s.complete = extend(v, completeFields()...)
	s.homeassistant = extend(v,
		f(req("platform"), schema.Literal("homeassistant")),
		f(req("event"), schema.AnyLiteral("start", "shutdown")))

	complexDict := schema.All(schema.Mapping, v.TemplateComplex)
	s.event = extend(v,
		f(req("platform"), schema.Literal("event")),
		f(req("event_type"), schema.All(schema.EnsureList, schema.ListOf(v.Template), validateEventTypes)),
		f(opt("event_data"), complexDict),
		f(opt("context"), complexDict))

	stateBase := []schema.Field{
		f(req("platform"), schema.Literal("state")),
		f(req("entity_id"), cv.EntityIDsOrUUIDs),
		f(opt("for"), v.PositiveTimePeriodTemplate),
		f(opt("attribute"), cv.MatchAll),
	}
	strMatch := schema.Any(schema.Str, schema.ListOf(schema.Str), schema.Literal(nil))
	// The groups are StateTriggerArgument members: their repr shows.
	excl := func(name, group string) schema.Key {
		return schema.Exclusive(name, group).WithMsg("two or more values in the same group of exclusion <StateTriggerArgument." +
			strings.ToUpper(group) + ": '" + group + "'>")
	}
	transitions := func(m schema.Validator) []schema.Field {
		return []schema.Field{
			f(excl("from", "from"), m),
			f(excl("not_from", "from"), m),
			f(excl("to", "to"), m),
			f(excl("not_to", "to"), m),
		}
	}
	s.stateState = extend(v, append(stateBase, transitions(strMatch)...)...)
	s.stateAttribute = extend(v, append(stateBase, transitions(cv.MatchAll)...)...)

	threshold := schema.Any(schema.CoerceFloat, schema.All(schema.Str, cv.EntityDomain("input_number", "number", "sensor", "zone")))
	s.numericState = schema.All(extend(v,
		f(req("platform"), schema.Literal("numeric_state")),
		f(req("entity_id"), cv.EntityIDsOrUUIDs),
		f(opt("below"), threshold),
		f(opt("above"), threshold),
		f(opt("value_template"), v.Template),
		f(opt("for"), v.PositiveTimePeriodTemplate),
		f(opt("attribute"), cv.MatchAll),
	), schema.Msg(schema.AtLeastOneKey("below", "above"), "at least one of [<NumericStateTriggerArgument.BELOW: 'below'>, "+
		"<NumericStateTriggerArgument.ABOVE: 'above'>] is required"), validateAboveBelow)

	timeEntity := schema.All(schema.Str, cv.EntityDomain("input_datetime", "sensor"))
	s.timeAtAt = schema.Any(schema.Time, timeEntity)
	withOffset := schema.NewDict(schema.PreventExtra,
		f(req("entity_id"), cv.EntityDomain("input_datetime", "sensor")),
		f(opt("offset"), schema.TimePeriod)).Validate
	validAtTemplate := func(x any) (any, error) {
		t, err := v.Template(x)
		if err != nil {
			return nil, err
		}
		if t.(*cv.Template).Static() {
			if _, err := s.timeAtAt(x); err != nil {
				return nil, err
			}
		}
		return t, nil
	}
	at := schema.Msg(schema.Any(schema.Time, timeEntity, withOffset, validAtTemplate),
		"Expected HH:MM, HH:MM:SS, an Entity ID with domain 'input_datetime' or 'sensor', "+
			"a combination of a timestamp sensor entity and an offset, or Limited Template")
	s.time = extend(v,
		f(req("platform"), schema.Literal("time")),
		f(req("at"), schema.All(schema.EnsureList, schema.ListOf(at))),
		f(opt("weekday"), schema.Any(schema.In(weekdays...), schema.All(schema.EnsureList, schema.ListOf(schema.In(weekdays...))))))

	s.timePattern = schema.All(extend(v,
		f(req("platform"), schema.Literal("time_pattern")),
		f(opt("hours"), timePattern(23)),
		f(opt("minutes"), timePattern(59)),
		f(opt("seconds"), timePattern(59)),
	), schema.AtLeastOneKey("hours", "minutes", "seconds"))

	s.template = extend(v,
		f(req("platform"), schema.Literal("template")),
		f(req("value_template"), v.Template),
		f(opt("for"), v.PositiveTimePeriodTemplate))
	return s
}

// moveOptionsToTopLevel is move_options_fields_to_top_level with
// TRIGGER_BASE_SCHEMA.
func (s *schemas) moveOptionsToTopLevel(config *pyval.Dict) *pyval.Dict {
	options, _ := config.GetStr("options")
	od, ok := options.(*pyval.Dict)
	if !ok {
		return config
	}
	rest := config.Copy()
	rest.Delete("options")
	v, err := s.base(rest)
	if err != nil {
		return config
	}
	out := v.(*pyval.Dict)
	for i := range od.Len() {
		k, x := od.At(i)
		_ = out.Set(k, x)
	}
	return out
}

// validateEventTypes is _validate_event_types.
func validateEventTypes(x any) (any, error) {
	for _, t := range x.(*pyval.List).Items {
		if tpl := t.(*cv.Template); tpl.Static() && tpl.Src == "state_reported" {
			return nil, schema.Errorf("Can't listen to state_reported in event trigger")
		}
	}
	return x, nil
}

// validateAboveBelow is validate_above_below.
func validateAboveBelow(x any) (any, error) {
	d := x.(*pyval.Dict)
	above, _ := d.GetStr("above")
	below, _ := d.GetStr("below")
	a, aok := above.(float64)
	b, bok := below.(float64)
	if aok && bok && a > b {
		return nil, schema.Errorf("A value can never be above " + pyval.Str(a) + " and below " + pyval.Str(b) +
			" at the same time. You probably want two different triggers.")
	}
	return x, nil
}

// timePattern is TimePattern(maximum).
func timePattern(maximum int64) schema.Validator {
	between := func(lo int64) error {
		return schema.Errorf("must be a value between " + strconv.FormatInt(lo, 10) + " and " + strconv.FormatInt(maximum, 10))
	}
	invalid := schema.Errorf("invalid time_pattern value")
	return func(x any) (any, error) {
		if x == "*" {
			return x, nil
		}
		var number int64
		if s, ok := x.(string); ok && strings.HasPrefix(s, "/") {
			n, ok := pyInt(s[1:])
			if !ok {
				return nil, invalid
			}
			if n == 0 {
				return nil, between(1)
			}
			number = n
		} else {
			n, ok := pyInt(x)
			if !ok {
				return nil, invalid
			}
			number, x = n, n
		}
		if number < 0 || number > maximum {
			return nil, between(0)
		}
		return x, nil
	}
}

// pyInt is int(x) for the values a time pattern can hold.
// shortcut: int() of None or a list raises TypeError in HA; here it is
// "invalid time_pattern value".
func pyInt(x any) (int64, bool) {
	switch v := x.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case string:
		s := strings.ReplaceAll(strings.TrimSpace(v), "_", "")
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || strings.HasPrefix(strings.TrimLeft(strings.TrimSpace(v), "+-"), "_") {
			return 0, false
		}
		return n, true
	}
	return 0, false
}
