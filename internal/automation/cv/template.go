// Package cv holds the parts of helpers/config_validation.py that need the
// template engine (cv.template and friends) and the static schemas of
// scripts, conditions and triggers (cv.SCRIPT_SCHEMA, cv.CONDITION_SCHEMA,
// cv.TRIGGER_SCHEMA), which nest each other.
//
// Validated configs are pyval values holding *Template, *ScriptVariables
// and pyval.TimeDelta where Home Assistant holds Template, ScriptVariables
// and timedelta.
package cv

import (
	"fmt"
	"maps"
	"slices"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Template is a validated template config value (helpers.template.Template).
type Template struct {
	Src string
	env *template.Env
}

// NewTemplate returns a template for src without validating it.
func NewTemplate(env *template.Env, src string) *Template { return &Template{Src: src, env: env} }

// Env is the environment the template renders in.
func (t *Template) Env() *template.Env { return t.env }

// Static is Template.is_static.
func (t *Template) Static() bool { return !template.IsTemplateString(t.Src) }

// String is Template.__repr__ (the render count is not kept).
func (t *Template) String() string { return fmt.Sprintf("Template<template=(%s) renders=0>", t.Src) }

// PyRepr renders the template as Python's repr does.
func (t *Template) PyRepr() string { return t.String() }

// Render is Template.async_render(variables): the output parsed into a
// value. Errors are *template.Error (TemplateError).
func (t *Template) Render(vars map[string]any) (any, error) {
	return t.render(vars, template.RenderOptions{ParseResult: true})
}

// RenderLimited is async_render(variables, limited=True).
func (t *Template) RenderLimited(vars map[string]any) (any, error) {
	return t.render(vars, template.RenderOptions{ParseResult: true, Limited: true})
}

// RenderString is async_render(variables, parse_result=False).
func (t *Template) RenderString(vars map[string]any) (string, error) {
	out, err := t.render(vars, template.RenderOptions{})
	if err != nil {
		return "", err
	}
	return out.(string), nil
}

func (t *Template) render(vars map[string]any, o template.RenderOptions) (any, error) {
	out, _, err := t.env.RenderHA(t.Src, vars, o)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// V holds the validators bound to a template environment.
type V struct {
	env *template.Env

	// Template is cv.template.
	Template schema.Validator
	// DynamicTemplate is cv.dynamic_template.
	DynamicTemplate schema.Validator
	// TemplateComplex is cv.template_complex.
	TemplateComplex schema.Validator
	// PositiveTimePeriodTemplate is cv.positive_time_period_template.
	PositiveTimePeriodTemplate schema.Validator
	// ScriptVariables is cv.SCRIPT_VARIABLES_SCHEMA.
	ScriptVariables schema.Validator

	// Script is cv.SCRIPT_SCHEMA; Action is cv.script_action.
	Script, Action schema.Validator
	// Condition and Conditions are cv.CONDITION_SCHEMA and
	// cv.CONDITIONS_SCHEMA; ConditionAction is cv.CONDITION_ACTION_SCHEMA.
	Condition, Conditions, ConditionAction schema.Validator
	// Trigger is cv.TRIGGER_SCHEMA; TriggerBase is cv.TRIGGER_BASE_SCHEMA.
	Trigger, TriggerBase schema.Validator
	// TriggerBaseFields are the fields of TriggerBase, for the platform
	// schemas that extend it.
	TriggerBaseFields []schema.Field
}

// Env returns the environment the templates compile with.
func (v *V) Env() *template.Env { return v.env }

// New builds the validators for env.
func New(env *template.Env) *V {
	v := &V{env: env}
	v.Template = v.template
	v.DynamicTemplate = v.dynamicTemplate
	v.TemplateComplex = v.templateComplex
	v.PositiveTimePeriodTemplate = schema.Any(PositiveTimePeriod, v.dynamicTemplate, v.positiveTimePeriodTemplateComplex)
	v.ScriptVariables = schema.All(strKeyedTemplates(v.templateComplex), func(x any) (any, error) {
		return &ScriptVariables{Vars: x.(*pyval.Dict)}, nil
	})
	v.buildScript()
	return v
}

func (v *V) compile(x any) (any, error) {
	t := &Template{Src: pyval.Str(x), env: v.env}
	if !t.Static() {
		if _, err := v.env.Compile(t.Src); err != nil {
			return nil, schema.Errorf("invalid template (" + template.AsError(err).Error() + ")")
		}
	}
	return t, nil
}

func templateTypeErr(x any) error {
	switch x.(type) {
	case nil:
		return schema.Errorf("template value is None")
	case *pyval.List, *pyval.Dict, *Template:
		return schema.Errorf("template value should be a string")
	}
	return nil
}

func (v *V) template(x any) (any, error) {
	if err := templateTypeErr(x); err != nil {
		return nil, err
	}
	return v.compile(x)
}

func (v *V) dynamicTemplate(x any) (any, error) {
	if err := templateTypeErr(x); err != nil {
		return nil, err
	}
	if !template.IsTemplateString(pyval.Str(x)) {
		return nil, schema.Errorf("template value does not contain a dynamic template")
	}
	return v.compile(x)
}

func (v *V) templateComplex(x any) (any, error) {
	switch y := x.(type) {
	case *pyval.List:
		out := pyval.NewList()
		for i, item := range y.Items {
			nv, err := v.templateComplex(item)
			if err != nil {
				return nil, schema.Prepend(err, int64(i))
			}
			out.Items = append(out.Items, nv)
		}
		return out, nil
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range y.Len() {
			k, item := y.At(i)
			nk, err := v.templateComplex(k)
			if err != nil {
				return nil, schema.Prepend(err, k)
			}
			nv, err := v.templateComplex(item)
			if err != nil {
				return nil, schema.Prepend(err, k)
			}
			if err := out.Set(nk, nv); err != nil {
				return nil, schema.Errorf(err.Error())
			}
		}
		return out, nil
	case string:
		if template.IsTemplateString(y) {
			return v.template(y)
		}
	}
	return x, nil
}

var timePeriodDictKeys = []any{"days", "hours", "minutes", "seconds", "milliseconds"}

// positiveTimePeriodTemplateComplex is
// _positive_time_period_template_complex.
func (v *V) positiveTimePeriodTemplateComplex(x any) (any, error) {
	d, ok := x.(*pyval.Dict)
	if !ok || d.Len() == 0 {
		return nil, schema.Errorf("template should be a dict")
	}
	nonNeg := schema.All(schema.CoerceFloat, schema.Range(schema.RangeOpts{Min: int64(0)}))
	for i := range d.Len() {
		k, el := d.At(i)
		ks, ok := k.(string)
		if !ok {
			return nil, schema.Errorf("key should be a string")
		}
		if !template.IsTemplateString(ks) {
			if _, err := schema.In(timePeriodDictKeys...)(ks); err != nil {
				return nil, err
			}
		}
		if s, ok := el.(string); !ok || !template.IsTemplateString(s) {
			if _, err := nonNeg(el); err != nil {
				return nil, err
			}
		}
	}
	return v.templateComplex(x)
}

// strKeyedTemplates is probatio.Schema({str: value}).
func strKeyedTemplates(value schema.Validator) schema.Validator {
	return func(x any) (any, error) {
		d, ok := x.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a mapping")
		}
		out := pyval.NewDict()
		var errs []*schema.Invalid
		for i := range d.Len() {
			k, item := d.At(i)
			if _, ok := k.(string); !ok {
				errs = append(errs, schema.Prepend(schema.Errorf("expected str"), k))
				continue
			}
			nv, err := value(item)
			if err != nil {
				errs = append(errs, schema.Prepend(err, k).Leaves()...)
				continue
			}
			_ = out.Set(k, nv)
		}
		if errs != nil {
			return nil, schema.Multiple(errs)
		}
		return out, nil
	}
}

// IsComplex is template.is_complex: whether v holds a template.
func IsComplex(v any) bool {
	switch x := v.(type) {
	case *Template:
		return true
	case *pyval.List:
		if slices.ContainsFunc(x.Items, IsComplex) {
			return true
		}
	case *pyval.Dict:
		for i := range x.Len() {
			k, item := x.At(i)
			if IsComplex(k) || IsComplex(item) {
				return true
			}
		}
	}
	return false
}

// RenderComplex is template.render_complex: every template in v rendered
// with vars. The first render error is returned.
func RenderComplex(v any, vars map[string]any, limited bool) (any, error) {
	switch x := v.(type) {
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			nv, err := RenderComplex(item, vars, limited)
			if err != nil {
				return nil, err
			}
			out.Items = append(out.Items, nv)
		}
		return out, nil
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			nk, err := RenderComplex(k, vars, limited)
			if err != nil {
				return nil, err
			}
			nv, err := RenderComplex(item, vars, limited)
			if err != nil {
				return nil, err
			}
			if err := out.Set(nk, nv); err != nil {
				return nil, &template.Error{Class: "TypeError", Msg: err.Error()}
			}
		}
		return out, nil
	case *Template:
		if limited {
			return x.RenderLimited(vars)
		}
		return x.Render(vars)
	}
	return v, nil
}

// ScriptVariables is a validated SCRIPT_VARIABLES_SCHEMA value
// (script_variables.ScriptVariables).
type ScriptVariables struct {
	Vars *pyval.Dict
}

// Render is ScriptVariables.async_render: run variables win, and each
// variable renders with the ones before it. run may be nil.
func (s *ScriptVariables) Render(run *pyval.Dict, limited bool) (*pyval.Dict, error) {
	if !IsComplex(s.Vars) {
		out := s.Vars.Copy()
		if run != nil {
			for i := range run.Len() {
				k, x := run.At(i)
				_ = out.Set(k, x)
			}
		}
		return out, nil
	}
	out := pyval.NewDict()
	if run != nil {
		out = run.Copy()
	}
	vars := VarsMap(out)
	for i := range s.Vars.Len() {
		k, x := s.Vars.At(i)
		if _, ok := out.Get(k); ok {
			continue
		}
		nv, err := RenderComplex(x, vars, limited)
		if err != nil {
			return nil, err
		}
		_ = out.Set(k, nv)
		vars[k.(string)] = nv
	}
	return out, nil
}

// VarsMap returns d as template variables.
func VarsMap(d *pyval.Dict) map[string]any {
	m := make(map[string]any, d.Len())
	for i := range d.Len() {
		k, x := d.At(i)
		if ks, ok := k.(string); ok {
			m[ks] = x
		}
	}
	return m
}

// SimpleRender is ScriptVariables.async_simple_render: only the
// variables, each rendered with run plus the ones before it.
func (s *ScriptVariables) SimpleRender(run map[string]any) (*pyval.Dict, error) {
	if !IsComplex(s.Vars) {
		return s.Vars, nil
	}
	vars := make(map[string]any, len(run)+s.Vars.Len())
	maps.Copy(vars, run)
	out := pyval.NewDict()
	for i := range s.Vars.Len() {
		k, x := s.Vars.At(i)
		nv, err := RenderComplex(x, vars, false)
		if err != nil {
			return nil, err
		}
		_ = out.Set(k, nv)
		vars[k.(string)] = nv
	}
	return out, nil
}
