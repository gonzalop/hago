package selector

// NumericThresholdSelector's selection validation.

import (
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// The NumericThresholdType members.
var (
	thresholdAbove   = pyval.StrEnum{Class: "NumericThresholdType", Name: "ABOVE", Value: "above"}
	thresholdBelow   = pyval.StrEnum{Class: "NumericThresholdType", Name: "BELOW", Value: "below"}
	thresholdBetween = pyval.StrEnum{Class: "NumericThresholdType", Name: "BETWEEN", Value: "between"}
	thresholdOutside = pyval.StrEnum{Class: "NumericThresholdType", Name: "OUTSIDE", Value: "outside"}
	thresholdAny     = pyval.StrEnum{Class: "NumericThresholdType", Name: "ANY", Value: "any"}
)

func anything(v any) (any, error) { return v, nil }

// thresholdEntry is _NUMERIC_THRESHOLD_VALUE_ENTRY_SCHEMA.
var thresholdEntry = schema.All(
	schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("active_choice"), schema.CoerceEnum("NumericThresholdActiveChoice", "number", "entity")),
		schema.F(schema.Optional("number"), schema.CoerceFloat),
		schema.F(schema.Optional("entity"), entityID),
		schema.F(schema.Optional("unit_of_measurement"), strOrNone),
	).Validate,
	anyMsg(schema.Any(
		schema.NewDict(schema.AllowExtra, schema.F(schema.Required("number"), anything)).Validate,
		schema.NewDict(schema.AllowExtra, schema.F(schema.Required("entity"), anything)).Validate,
	), "Value entry must contain at least one of 'number' or 'entity'"),
	func(v any) (any, error) { // _validate_numeric_threshold_active_choice
		d := v.(*pyval.Dict)
		choice, hasChoice := d.GetStr("active_choice")
		if !hasChoice {
			if has(d, "number") && has(d, "entity") {
				return nil, schema.Errorf("Value entry contains both 'number' and 'entity'; set 'active_choice' to disambiguate")
			}
			return d, nil
		}
		if c := pyval.Str(choice); !has(d, c) {
			return nil, schema.Errorf("active_choice is '" + c + "' but '" + c + "' key is missing")
		}
		return d, nil
	},
	func(v any) (any, error) { // _extract_numeric_threshold_entry
		d := v.(*pyval.Dict)
		choice, hasChoice := d.GetStr("active_choice")
		if !hasChoice {
			return d, nil
		}
		if choice == "entity" {
			return pyval.DictOf("entity", get(d, "entity")), nil
		}
		out := pyval.DictOf("number", get(d, "number"))
		if u, ok := d.GetStr("unit_of_measurement"); ok {
			_ = out.Set("unit_of_measurement", u)
		}
		return out, nil
	},
)

// thresholdEntries are the threshold's value entries for its type.
func thresholdEntries(d *pyval.Dict) []*pyval.Dict {
	keys := []string{"value_min", "value_max"}
	if t := get(d, "type"); pyval.Equal(t, "above") || pyval.Equal(t, "below") {
		keys = []string{"value"}
	}
	var out []*pyval.Dict
	for _, k := range keys {
		e, _ := get(d, k).(*pyval.Dict)
		if e == nil {
			e = pyval.NewDict()
		}
		out = append(out, e)
	}
	return out
}

// thresholdValue is _NUMERIC_THRESHOLD_VALUE_SCHEMA.
var thresholdValue = schema.All(
	schema.Any(
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("type"), schema.In(thresholdAbove, thresholdBelow)),
			schema.F(schema.Required("value"), thresholdEntry)).Validate,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("type"), schema.In(thresholdBetween, thresholdOutside)),
			schema.F(schema.Required("value_min"), thresholdEntry),
			schema.F(schema.Required("value_max"), thresholdEntry)).Validate,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("type"), schema.In(thresholdAny))).Validate,
	),
	func(v any) (any, error) { // _validate_numeric_threshold_range
		d := v.(*pyval.Dict)
		if t := get(d, "type"); !pyval.Equal(t, "between") && !pyval.Equal(t, "outside") {
			return d, nil
		}
		e := thresholdEntries(d)
		lo, okLo := e[0].GetStr("number")
		hi, okHi := e[1].GetStr("number")
		if okLo && okHi && lo != nil && hi != nil && lo.(float64) > hi.(float64) {
			return nil, schema.Errorf("value_min (" + pyval.Repr(lo) + ") must not be greater than value_max (" + pyval.Repr(hi) + ")")
		}
		return d, nil
	},
)

// NumericThreshold is NumericThresholdSelector.__call__ for a config with
// mode, unit_of_measurement (a list) and number (a number selector
// config); the config is not validated.
func NumericThreshold(cfg *pyval.Dict) schema.Validator {
	vs := []schema.Validator{thresholdValue}
	if get(cfg, "mode") != "changed" {
		vs = append(vs, func(v any) (any, error) { // _validate_numeric_threshold_not_any
			if pyval.Equal(get(v.(*pyval.Dict), "type"), "any") {
				return nil, schema.Errorf("Threshold type 'any' is only allowed when mode is 'changed'")
			}
			return v, nil
		})
	}
	if allowed, _ := get(cfg, "unit_of_measurement").(*pyval.List); allowed != nil && len(allowed.Items) > 0 {
		vs = append(vs, func(v any) (any, error) { // _validate_numeric_threshold_unit
			for _, e := range thresholdEntries(v.(*pyval.Dict)) {
				if !has(e, "number") {
					continue
				}
				u, ok := e.GetStr("unit_of_measurement")
				if !ok {
					return nil, schema.Errorf("Missing unit_of_measurement, expected one of " + pyval.Repr(allowed))
				}
				if in, _ := pyval.Contains(allowed, u); !in {
					return nil, schema.Errorf("Invalid unit_of_measurement '" + pyval.Str(u) + "', expected one of " + pyval.Repr(allowed))
				}
			}
			return v, nil
		})
	}
	if number, _ := get(cfg, "number").(*pyval.Dict); number != nil {
		lo, hasLo := number.GetStr("min")
		hi, hasHi := number.GetStr("max")
		vs = append(vs, func(v any) (any, error) { // _validate_numeric_threshold_number_range
			for _, e := range thresholdEntries(v.(*pyval.Dict)) {
				n, ok := e.GetStr("number")
				if !ok {
					continue
				}
				if hasLo && lo != nil && n.(float64) < lo.(float64) {
					return nil, schema.Errorf("Value " + pyval.Repr(n) + " is less than the minimum " + pyval.Repr(lo))
				}
				if hasHi && hi != nil && n.(float64) > hi.(float64) {
					return nil, schema.Errorf("Value " + pyval.Repr(n) + " is greater than the maximum " + pyval.Repr(hi))
				}
			}
			return v, nil
		})
	}
	return schema.All(vs...)
}

func has(d *pyval.Dict, k string) bool { _, ok := d.GetStr(k); return ok }

// strOrNone is probatio's Any(str, None): "expected str or None".
func strOrNone(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if _, ok := pyval.AsStr(v); ok {
		return v, nil
	}
	return nil, schema.Errorf("expected str or None")
}

// anyMsg is probatio's Any(..., msg=msg): the message without a path.
func anyMsg(f schema.Validator, msg string) schema.Validator {
	return func(v any) (any, error) {
		out, err := f(v)
		if err != nil {
			return nil, schema.Errorf(msg)
		}
		return out, nil
	}
}
