package template

import (
	"errors"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// MaxTemplateOutput is MAX_TEMPLATE_OUTPUT in homeassistant.helpers.template.
const MaxTemplateOutput = 256 * 1024

// IsTemplateString reports whether s contains template syntax, as
// homeassistant.helpers.template.is_template_string does. Templates without
// it are static: they are never compiled or rendered.
func IsTemplateString(s string) bool {
	return strings.Contains(s, "{") &&
		(strings.Contains(s, "{%") || strings.Contains(s, "{{") || strings.Contains(s, "{#"))
}

// Error is homeassistant.exceptions.TemplateError. Its message is
// "<ExceptionClass>: <message>" of the underlying error.
type Error struct {
	Class string
	Msg   string
	Err   error
}

func (e *Error) Error() string { return e.Class + ": " + e.Msg }

func (e *Error) Unwrap() error { return e.Err }

// AsError wraps a compile or render error the way Home Assistant
// does, naming the Python exception class.
func AsError(err error) *Error {
	if te, ok := errors.AsType[*Error](err); ok {
		return te
	}
	if se, ok := errors.AsType[*SyntaxError](err); ok {
		return &Error{Class: "TemplateSyntaxError", Msg: se.Msg, Err: err}
	}
	if pe, ok := errors.AsType[*pyval.Error](err); ok {
		return &Error{Class: pe.Kind, Msg: pe.Msg, Err: err}
	}
	return &Error{Class: "Exception", Msg: err.Error(), Err: err}
}

// RenderOptions are the flags of Template.async_render.
type RenderOptions struct {
	// ParseResult converts the output into a native value (HA's default).
	ParseResult bool
	Limited     bool
	Strict      bool
	// Setup configures the Renderer before rendering (warnings, tracking).
	Setup func(*Renderer)
}

// RenderHA renders src with Home Assistant's Template.async_render
// semantics: static templates are returned as-is, output is stripped and
// size-limited, and with ParseResult the output is parsed into a value.
// rendered is the stripped output before parsing.
func (e *Env) RenderHA(src string, vars map[string]any, o RenderOptions) (result any, rendered string, err error) {
	if !IsTemplateString(src) {
		if !o.ParseResult {
			return src, src, nil
		}
		return ParseResult(src), src, nil
	}
	tpl, err := e.Compile(src)
	if err != nil {
		return nil, "", AsError(err)
	}
	out, err := tpl.Render(vars, func(r *Renderer) {
		if o.Strict {
			r.strict = true
		}
		r.limited = o.Limited
		if o.Setup != nil {
			o.Setup(r)
		}
	})
	if err != nil {
		return nil, "", AsError(err)
	}
	if len(out) > MaxTemplateOutput {
		return nil, "", &Error{Class: "TemplateError", Msg: "Template output exceeded maximum size of 262144 characters"}
	}
	rendered = strings.TrimFunc(out, isPyStripSpace)
	if !o.ParseResult {
		return rendered, rendered, nil
	}
	return ParseResult(rendered), rendered, nil
}

func isPyStripSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// isNumeric matches HA's _IS_NUMERIC: ^[+-]?(?!0\d)\d*(?:\.\d*)?$ (ASCII).
func isNumeric(s string) bool {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	if i+1 < len(s) && s[i] == '0' && isDigit(s[i+1]) {
		return false
	}
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && isDigit(s[i]) {
			i++
		}
	}
	return i == len(s)
}

// ParseResult converts rendered output into a native value like HA's
// _parse_result: numbers that look like numbers, and Python literals
// (lists, dicts, sets, tuples, booleans, None). Strings, complex numbers and
// numbers written in a non-plain form (1e3, 0x10, 1_000) stay strings.
func ParseResult(rendered string) any {
	if isNumeric(rendered) {
		if strings.Contains(rendered, ".") {
			if f, err := pyval.ParseFloat(rendered); err == nil {
				return f
			}
		} else if v, err := pyval.LiteralEval(strings.TrimPrefix(rendered, "+")); err == nil && pyval.IsInt(v) {
			return v
		}
	}
	v, err := pyval.LiteralEval(rendered)
	if err != nil {
		return rendered
	}
	switch v.(type) {
	case string, pyval.Complex:
		return rendered
	case bool:
		return v
	case int64, float64:
		if isNumeric(rendered) {
			return v
		}
		return rendered
	}
	if pyval.IsInt(v) && !isNumeric(rendered) {
		return rendered
	}
	return v
}

// RenderToInfo is Template.async_render_to_info: it renders src like
// RenderHA and records what the render read. Render errors end up in
// info.Err; rendered is the output before parsing.
func (e *Env) RenderToInfo(src string, vars map[string]any, o RenderOptions) (info *RenderInfo, rendered string) {
	info = NewRenderInfo()
	if !IsTemplateString(src) {
		rendered = strings.TrimFunc(src, isPyStripSpace)
		info.Result = rendered
		info.freezeStatic()
		return info, rendered
	}
	setup := o.Setup
	o.Setup = func(r *Renderer) {
		r.Info = info
		if setup != nil {
			setup(r)
		}
	}
	info.Result, rendered, info.Err = e.RenderHA(src, vars, o)
	info.freeze()
	return info, rendered
}
