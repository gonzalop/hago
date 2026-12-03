// Package schema is the subset of probatio (Home Assistant's voluptuous
// successor) and helpers/config_validation.py that service schemas need:
// mapping schemas with Required/Optional/Exclusive/Inclusive/Remove keys
// and the common validators, with probatio's error messages and paths.
//
// Values are pyval values: nil, bool, int64, float64, string,
// *pyval.List, pyval.Tuple and *pyval.Dict.
package schema

import (
	"regexp"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// Invalid is a validation error (probatio.Invalid). When validation
// collects several errors (MultipleInvalid), the receiver is the first one
// and Errors holds all of them; str() of a MultipleInvalid is its first
// error, as in probatio.
type Invalid struct {
	Msg  string
	Path []any // string keys, int indexes and Group segments
	// Candidates are the "did you mean" suggestions already in Msg.
	Candidates []string
	// Code is probatio's error code where config.py reads it.
	Code           string
	TranslationKey string
	Placeholders   map[string]any
	Errors         []*Invalid
}

// Group is the path segment of an Exclusive or Inclusive group
// (VirtualPathComponent); it renders as <name>.
type Group string

// PyRepr renders the group like VirtualPathComponent.
func (g Group) PyRepr() string { return "<" + string(g) + ">" }

// Raise is an exception other than Invalid raised by a validator: it stops
// validation and reaches the caller as Err.
type Raise struct{ Err error }

func (r *Raise) Error() string { return r.Err.Error() }
func (r *Raise) Unwrap() error { return r.Err }

// Errorf returns an Invalid without a path.
func Errorf(msg string) *Invalid { return &Invalid{Msg: msg} }

func (e *Invalid) Error() string {
	if len(e.Path) == 0 {
		return e.Msg
	}
	return e.Msg + " at '" + RenderPath(e.Path) + "'"
}

// leaves returns the individual errors of e.
func (e *Invalid) leaves() []*Invalid {
	if len(e.Errors) > 0 {
		return e.Errors
	}
	return []*Invalid{e}
}

// prepend returns err with the path prefix added to every leaf.
func prepend(err error, prefix ...any) *Invalid {
	iv := asInvalid(err)
	var out []*Invalid
	for _, l := range iv.leaves() {
		out = append(out, &Invalid{
			Msg:            l.Msg,
			Candidates:     l.Candidates,
			Code:           l.Code,
			TranslationKey: l.TranslationKey,
			Placeholders:   l.Placeholders,
			Path:           append(append([]any{}, prefix...), l.Path...),
		})
	}
	return multiple(out)
}

// multiple returns the MultipleInvalid of errs (the first, carrying all).
func multiple(errs []*Invalid) *Invalid {
	if len(errs) == 1 {
		return errs[0]
	}
	first := *errs[0]
	first.Errors = errs
	return &first
}

// asInvalid converts a validator error; a plain error becomes its message.
func asInvalid(err error) *Invalid {
	if iv, ok := err.(*Invalid); ok {
		return iv
	}
	return &Invalid{Msg: err.Error()}
}

var bareKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

const maxPathSegment = 500

// RenderPath renders an error path as probatio does: dotted bare keys,
// [n] indexes and [repr] for anything else.
func RenderPath(path []any) string {
	var b strings.Builder
	for _, seg := range path {
		switch s := seg.(type) {
		case string:
			if len(s) <= maxPathSegment && bareKey.MatchString(s) {
				if b.Len() > 0 {
					b.WriteByte('.')
				}
				b.WriteString(s)
				continue
			}
		case Group:
			if len(s)+2 <= maxPathSegment && bareKey.MatchString(string(s)) {
				if b.Len() > 0 {
					b.WriteByte('.')
				}
				b.WriteString(s.PyRepr())
				continue
			}
		case int:
			b.WriteString("[" + pyval.Str(int64(s)) + "]")
			continue
		case int64:
			b.WriteString("[" + pyval.Str(s) + "]")
			continue
		}
		text := pyval.Repr(seg)
		if len(text) > maxPathSegment {
			text = text[:maxPathSegment-3] + "..."
		}
		b.WriteString("[" + text + "]")
	}
	return b.String()
}

// suggest appends probatio's ", did you mean ...?" to msg when value is a
// string close to members of pool.
func suggest(e *Invalid, value any, pool []string) *Invalid {
	return suggestAs(e, value, pool, func(s string) string { return pyval.Repr(s) })
}

// suggestAs is suggest with the candidates rendered by repr.
func suggestAs(e *Invalid, value any, pool []string, repr func(string) string) *Invalid {
	s, ok := value.(string)
	if !ok || len(pool) == 0 {
		return e
	}
	c := closeMatches(s, pool, 3, 0.7)
	if len(c) == 0 {
		return e
	}
	quoted := make([]string, len(c))
	for i, x := range c {
		quoted[i] = repr(x)
	}
	text := quoted[0]
	if len(quoted) > 1 {
		text = strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
	}
	e.Msg += ", did you mean " + text + "?"
	e.Candidates = c
	return e
}

// CodeExtraKeys is probatio's extra_keys_not_allowed code.
const CodeExtraKeys = "extra_keys_not_allowed"

// Prepend returns err as an Invalid with prefix added to every leaf's path.
func Prepend(err error, prefix ...any) *Invalid { return prepend(err, prefix...) }

// Multiple returns the MultipleInvalid of errs (nil when errs is empty).
func Multiple(errs []*Invalid) *Invalid {
	if len(errs) == 0 {
		return nil
	}
	return multiple(errs)
}

// Leaves returns the individual errors of e.
func (e *Invalid) Leaves() []*Invalid { return e.leaves() }

// NestedGet walks data along path (dict keys, list/string indexes, and Group
// segments) and returns the value at that path, or nil if unreachable.
func NestedGet(data any, path []any) any {
	for _, p := range path {
		switch d := data.(type) {
		case *pyval.Dict:
			// A group is probatio's VirtualPathComponent: a str of the
			// group's name (shown as <name>), looked up as such.
			if g, isGroup := p.(Group); isGroup {
				p = string(g)
			}
			v, ok := d.Get(p)
			if !ok {
				return nil
			}
			data = v
		case *pyval.List:
			i, ok := p.(int)
			if i64, is64 := p.(int64); is64 {
				i, ok = int(i64), true
			}
			if !ok || i < -len(d.Items) || i >= len(d.Items) {
				return nil
			}
			if i < 0 {
				i += len(d.Items)
			}
			data = d.Items[i]
		case string:
			i, ok := p.(int)
			if i64, is64 := p.(int64); is64 {
				i, ok = int(i64), true
			}
			rs := []rune(d)
			if !ok || i < -len(rs) || i >= len(rs) {
				return nil
			}
			if i < 0 {
				i += len(rs)
			}
			data = string(rs[i])
		default:
			return nil
		}
	}
	return data
}
