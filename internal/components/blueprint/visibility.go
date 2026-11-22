package blueprint

import (
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Condition operators (ConditionOperator in field_visibility.py).
const (
	opEq        = "eq"
	opNotEq     = "not_eq"
	opIn        = "in"
	opNotIn     = "not_in"
	opExists    = "exists"
	opNotExists = "not_exists"
)

var (
	visValueSchema = schema.Any(schema.Str, schema.Int, schema.Float, schema.Bool)

	visConditionSchema = schema.Any(
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("field"), schema.Str),
			schema.F(schema.Optional("operator"), schema.In(opEq, opNotEq)),
			schema.F(schema.Required("value"), visValueSchema),
		).Validate,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("field"), schema.Str),
			schema.F(schema.Required("operator"), schema.In(opIn, opNotIn)),
			schema.F(schema.Required("value"), schema.ListOf(visValueSchema)),
		).Validate,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("field"), schema.Str),
			schema.F(schema.Required("operator"), schema.In(opExists, opNotExists)),
		).Validate,
	)

	// VisibleSchema is VISIBLE_SCHEMA in homeassistant/helpers/field_visibility.py.
	VisibleSchema = schema.Any(schema.Bool, visConditionSchema, schema.ListOf(visConditionSchema))
)

// FieldVisibility pairs an input field name with its combined visible option.
type FieldVisibility struct {
	Name    string
	Visible any
}

// CombineVisible merges section and input visible options as _combine_visible.
func CombineVisible(options ...any) any {
	conds := pyval.NewList()
	for _, v := range options {
		if v == nil || v == true {
			continue
		}
		if v == false {
			return false
		}
		if l, ok := v.(*pyval.List); ok {
			conds.Items = append(conds.Items, l.Items...)
		} else {
			conds.Items = append(conds.Items, v)
		}
	}
	return conds
}

// EvaluateCondition evaluates a single validated field visibility condition.
func EvaluateCondition(cond, data *pyval.Dict) bool {
	if cond == nil || data == nil {
		return false
	}
	fieldVal, _ := cond.GetStr("field")
	field, _ := fieldVal.(string)
	actual, _ := data.GetStr(field)
	op := opEq
	if rawOp, ok := cond.GetStr("operator"); ok {
		if s, ok := rawOp.(string); ok {
			op = s
		}
	}
	val, _ := cond.GetStr("value")
	switch op {
	case opEq:
		return pyval.Equal(val, actual)
	case opNotEq:
		return !pyval.Equal(val, actual)
	case opIn:
		l, _ := val.(*pyval.List)
		if l == nil {
			return false
		}
		for _, item := range l.Items {
			if pyval.Equal(actual, item) {
				return true
			}
		}
		return false
	case opNotIn:
		l, _ := val.(*pyval.List)
		if l == nil {
			return true
		}
		for _, item := range l.Items {
			if pyval.Equal(actual, item) {
				return false
			}
		}
		return true
	case opExists:
		return actual != nil && actual != ""
	case opNotExists:
		return actual == nil || actual == ""
	}
	return false
}

// IsFieldVisible returns true if visibleCondition matches data.
func IsFieldVisible(visibleCondition any, data *pyval.Dict) bool {
	if visibleCondition == true {
		return true
	}
	if visibleCondition == false {
		return false
	}
	var conds []any
	if l, ok := visibleCondition.(*pyval.List); ok {
		conds = l.Items
	} else if visibleCondition != nil {
		conds = []any{visibleCondition}
	}
	for _, c := range conds {
		d, ok := c.(*pyval.Dict)
		if !ok || !EvaluateCondition(d, data) {
			return false
		}
	}
	return true
}

// GetHiddenFields returns the names of fields whose visible condition does not
// match data, hiding iteratively in definition order so hidden fields read
// as absent to later conditions.
func GetHiddenFields(visibleByField []FieldVisibility, data *pyval.Dict) map[string]bool {
	values := pyval.NewDict()
	if data != nil {
		values = data.Copy()
	}
	hidden := map[string]bool{}
	changed := true
	for changed {
		changed = false
		for _, fv := range visibleByField {
			if !hidden[fv.Name] && !IsFieldVisible(fv.Visible, values) {
				hidden[fv.Name] = true
				values.Delete(fv.Name)
				changed = true
			}
		}
	}
	return hidden
}
