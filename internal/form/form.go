// Package form is a config flow form's data schema: a mapping schema that
// validates user input like probatio and describes itself like
// probatio.to_field_list with cv.custom_serializer (what the flow views
// send the frontend). hago's schema.Validators are opaque functions, so a
// form field's value carries both its validator and its field hints.
//
// shortcut: `visible` field conditions (helpers/field_visibility.py) are
// not ported; only AI integrations' flows use them.
package form

import (
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
)

// Value is a field's value schema.
type Value struct {
	check schema.Validator
	hints *pyval.Dict // the field's value dict, copied on use
	clamp bool        // Clamp's bounds replace the ones before it
	parts []Value     // All's members
	sect  *Schema     // a section's schema
	open  bool        // a section's expanded
}

// Validate validates a value.
func (v Value) Validate(x any) (any, error) { return v.check(x) }

// ReadOnly reports a selector whose config sets read_only.
func (v Value) ReadOnly() bool {
	if v.hints == nil {
		return false
	}
	sel, _ := v.hints.GetStr("selector")
	d, _ := sel.(*pyval.Dict)
	if d == nil || d.Len() == 0 {
		return false
	}
	_, cfg := d.At(0)
	c, _ := cfg.(*pyval.Dict)
	if c == nil {
		return false
	}
	ro, _ := c.GetStr("read_only")
	return ro == true
}

// fieldHints is _serialize_value.
func (v Value) fieldHints() *pyval.Dict {
	switch {
	case v.sect != nil:
		return pyval.DictOf("type", "expandable", "schema", v.sect.Serialize(), "expanded", v.open)
	case v.parts != nil:
		return mergeAll(v.parts)
	case v.hints == nil:
		return pyval.NewDict()
	}
	return v.hints.Copy()
}

func typed(check schema.Validator, typ string) Value {
	return Value{check: check, hints: pyval.DictOf("type", typ)}
}

// Values for cv.string, cv.boolean, the str/int/bool/float types and
// Coerce(int)/Coerce(float).
var (
	String      = typed(schema.String, "string")
	Boolean     = typed(schema.Boolean, "boolean")
	Str         = typed(schema.Str, "string")
	Int         = typed(schema.Int, "integer")
	Bool        = typed(schema.Bool, "boolean")
	Float       = typed(schema.Float, "float")
	CoerceInt   = typed(schema.CoerceInt, "integer")
	CoerceFloat = typed(schema.CoerceFloat, "float")
	// PositiveInt is cv.positive_int.
	PositiveInt = All(CoerceInt, Range(int64(0), nil))
)

// Custom is a value with its own validator and field hints (nil: none).
func Custom(check schema.Validator, hints *pyval.Dict) Value {
	return Value{check: check, hints: hints}
}

// Constant is a literal value the input must equal.
func Constant(v any) Value {
	return Value{check: schema.Literal(v), hints: pyval.DictOf("type", "constant", "value", v)}
}

// In is probatio.In over a list: each value is its own label.
func In(values ...any) Value {
	pairs := make([][2]any, len(values))
	for i, v := range values {
		pairs[i] = [2]any{v, v}
	}
	return InLabelled(pairs...)
}

// InLabelled is probatio.In over a mapping of value to label.
func InLabelled(pairs ...[2]any) Value {
	vals := make([]any, len(pairs))
	opts := pyval.NewList()
	for i, p := range pairs {
		vals[i] = p[0]
		opts.Items = append(opts.Items, pyval.Tuple{p[0], p[1]})
	}
	return Value{check: schema.In(vals...), hints: pyval.DictOf("type", "select", "options", opts)}
}

// Maybe is probatio.Maybe: Any(v, None).
func Maybe(v Value) Value {
	h := v.fieldHints()
	_ = h.Set("allow_none", true)
	return Value{check: schema.Any(v.check, schema.Literal(nil)), hints: h}
}

// All is probatio.All: every member in turn, the field hints merged with
// bounds narrowed.
func All(vs ...Value) Value {
	checks := make([]schema.Validator, len(vs))
	for i, v := range vs {
		checks[i] = v.check
	}
	return Value{check: schema.All(checks...), parts: vs}
}

func bounds(minKey, maxKey string, lo, hi any) *pyval.Dict {
	h := pyval.NewDict()
	if lo != nil {
		_ = h.Set(minKey, lo)
	}
	if hi != nil {
		_ = h.Set(maxKey, hi)
	}
	return h
}

// Range is probatio.Range(min=lo, max=hi); nil is unbounded.
func Range(lo, hi any) Value {
	return Value{check: schema.Range(schema.RangeOpts{Min: lo, Max: hi}), hints: bounds("valueMin", "valueMax", lo, hi)}
}

// Clamp is probatio.Clamp(min=lo, max=hi).
func Clamp(lo, hi any) Value {
	return Value{check: schema.Clamp(lo, hi), hints: bounds("valueMin", "valueMax", lo, hi), clamp: true}
}

// Length is probatio.Length(min=lo, max=hi); a negative bound is unset.
func Length(lo, hi int) Value {
	var l, h any
	if lo >= 0 {
		l = int64(lo)
	}
	if hi >= 0 {
		h = int64(hi)
	}
	return Value{check: schema.Length(lo, hi), hints: bounds("lengthMin", "lengthMax", l, h)}
}

// Selector is a selector instance as a value.
func Selector(s *selector.Selector) Value {
	return Value{check: s.Validate, hints: s.Serialize()}
}

// Sel is Selector(selector.Must(typ, config)).
func Sel(typ string, config *pyval.Dict) Value { return Selector(selector.Must(typ, config)) }

// Section is data_entry_flow.section: a nested schema the frontend shows
// as an expandable panel.
func Section(s *Schema, collapsed bool) Value {
	return Value{check: func(x any) (any, error) { return s.Validate(x) }, sect: s, open: !collapsed}
}

var minKeys = map[string]bool{"valueMin": true, "lengthMin": true}
var maxKeys = map[string]bool{"valueMax": true, "lengthMax": true}

// mergeAll is All()'s field hints: nested All()s flattened, later hints
// overwriting, bounds narrowed (a Clamp's replace).
func mergeAll(vs []Value) *pyval.Dict {
	merged := pyval.NewDict()
	var walk func([]Value)
	walk = func(vs []Value) {
		for _, v := range vs {
			if v.parts != nil {
				walk(v.parts)
				continue
			}
			h := v.fieldHints()
			for i := range h.Len() {
				k, x := h.At(i)
				key := k.(string)
				cur, ok := merged.GetStr(key)
				if !v.clamp && ok && cur != nil && (minKeys[key] || maxKeys[key]) {
					less, err := pyval.Less(cur, x)
					if err == nil && (less == maxKeys[key]) {
						x = cur
					}
				}
				_ = merged.Set(key, x)
			}
		}
	}
	walk(vs)
	return merged
}

// Field is one key of a form.
type Field struct {
	Key   schema.Key
	Value Value
	// Description is the marker's description; add_suggested_values sets
	// {"suggested_value": v}.
	Description *pyval.Dict
	// Secret is probatio.Secret: the field is a password.
	Secret bool
	// Plain is a key without a marker: optional, but serialized without
	// "optional".
	Plain bool
}

// F is a field shorthand.
func F(k schema.Key, v Value) Field { return Field{Key: k, Value: v} }

// Schema is a form's data schema (probatio.Schema of a dict, extra keys
// not allowed).
type Schema struct {
	Fields []Field
	dict   *schema.Dict
}

// New builds a form schema.
func New(fields ...Field) *Schema {
	fs := make([]schema.Field, len(fields))
	for i, f := range fields {
		fs[i] = schema.F(f.Key, f.Value.check)
	}
	return &Schema{Fields: fields, dict: schema.NewDict(schema.PreventExtra, fs...)}
}

// Validate is calling the schema on user input.
func (s *Schema) Validate(in any) (*pyval.Dict, error) {
	out, err := s.dict.Validate(in)
	if err != nil {
		return nil, err
	}
	return out.(*pyval.Dict), nil
}

// Serialize is probatio.to_field_list(schema, custom_serializer=cv.custom_serializer).
func (s *Schema) Serialize() *pyval.List {
	out := pyval.NewList()
	for _, f := range s.Fields {
		d := f.Value.fieldHints()
		_ = d.Set("name", f.Key.Name)
		if f.Description != nil {
			_ = d.Set("description", f.Description)
		}
		_ = d.Set("required", f.Key.IsRequired())
		if f.Key.IsOptional() && !f.Plain {
			_ = d.Set("optional", true)
		}
		if v, ok := f.Key.DefaultValue(); ok {
			_ = d.Set("default", v)
		}
		if f.Secret {
			_ = d.Set("secret", true)
		}
		out.Items = append(out.Items, d)
	}
	return out
}

// WithSuggested is FlowHandler.add_suggested_values_to_schema: a copy with
// the values as suggested_value descriptions, a section's from its own
// mapping.
func (s *Schema) WithSuggested(values *pyval.Dict) *Schema {
	fields := make([]Field, len(s.Fields))
	for i, f := range s.Fields {
		fields[i] = f
		if values == nil {
			continue
		}
		v, ok := values.GetStr(f.Key.Name)
		if !ok {
			continue
		}
		if f.Value.sect != nil {
			nested, _ := v.(*pyval.Dict)
			f.Value.sect = f.Value.sect.WithSuggested(nested)
			fields[i] = f
			continue
		}
		fields[i].Description = pyval.DictOf("suggested_value", v)
	}
	return New(fields...)
}

// Errors is the schema_errors FlowManager._async_configure builds from a
// validation error: a top-level field's message under its name, anything
// else (nested paths, unknown keys) under "base" as str(error). It is nil
// when err is not a validation error.
func (s *Schema) Errors(err error) *pyval.Dict {
	iv, ok := err.(*schema.Invalid)
	if !ok {
		return nil
	}
	out := pyval.NewDict()
	for _, l := range iv.Leaves() {
		if len(l.Path) == 1 {
			if name, ok := l.Path[0].(string); ok && s.has(name) {
				_ = out.Set(name, l.Msg)
				continue
			}
		}
		base, ok := out.GetStr("base")
		if !ok {
			base = pyval.NewList()
			_ = out.Set("base", base)
		}
		b := base.(*pyval.List)
		b.Items = append(b.Items, l.Error())
	}
	return out
}

func (s *Schema) has(name string) bool {
	for _, f := range s.Fields {
		if f.Key.Name == name {
			return true
		}
	}
	return false
}
