package template

import (
	"errors"

	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
)

// registerRegex is RegexExtension: Python re through internal/pyre.
func registerRegex(e *Env) {
	compile := func(find any, ignorecase any) (*pyre.Regexp, error) {
		s, ok := find.(string)
		if !ok {
			return nil, pyval.TypeError("first argument must be string or compiled pattern")
		}
		var flags pyre.Flag
		if pyval.Truthy(ignorecase) {
			flags = pyre.IgnoreCase
		}
		re, err := pyre.Compile(s, flags)
		if pe, ok := errors.AsType[*pyre.Error](err); ok {
			return nil, pyval.Errorf("PatternError", "%s", pe.Error())
		}
		return re, err
	}
	// value is regex_*'s str(value).
	value := func(v any) string {
		if s, ok := v.(string); ok {
			return s
		}
		return pyval.Str(v)
	}
	findall := func(a []any) (any, error) {
		re, err := compile(a[1], a[2])
		if err != nil {
			return nil, err
		}
		ms, err := re.FindAll(value(a[0]), 0)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(ms))
		for i, m := range ms {
			switch re.Groups {
			case 0, 1:
				out[i], _ = m.Group(min(re.Groups, 1))
			default:
				t := make(pyval.Tuple, re.Groups)
				for g := range t {
					t[g], _ = m.Group(g + 1)
				}
				out[i] = t
			}
		}
		return pyval.NewList(out...), nil
	}
	find := func(name string, search bool) hostFn {
		return func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, []string{"value", "find", "ignorecase"}, pyval.Required, "", false)
			if err != nil {
				return nil, err
			}
			re, err := compile(a[1], a[2])
			if err != nil {
				return nil, err
			}
			var m *pyre.Match
			if search {
				m, err = re.Search(value(a[0]))
			} else {
				m, err = re.Match(value(a[0]))
			}
			return m != nil, err
		}
	}
	e.define("regex_match", find("regex_match", false), false, true, false)
	e.define("match", find("regex_match", false), false, false, true)
	e.define("regex_search", find("regex_search", true), false, true, false)
	e.define("search", find("regex_search", true), false, false, true)

	e.define("regex_replace", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("regex_replace", args, kwargs, []string{"value", "find", "replace", "ignorecase"}, "", "", "", false)
		if err != nil {
			return nil, err
		}
		re, err := compile(a[1], a[3])
		if err != nil {
			return nil, err
		}
		repl, ok := a[2].(string)
		if !ok {
			return nil, pyval.TypeError("expected str instance, %s found", pyval.TypeName(a[2]))
		}
		out, err := re.Sub(repl, value(a[0]), 0)
		if pe, ok := errors.AsType[*pyre.Error](err); ok {
			return nil, pyval.Errorf("PatternError", "%s", pe.Error())
		}
		return out, err
	}, false, true, false)

	e.define("regex_findall", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("regex_findall", args, kwargs, []string{"value", "find", "ignorecase"}, pyval.Required, "", false)
		if err != nil {
			return nil, err
		}
		return findall(a)
	}, false, true, false)

	e.define("regex_findall_index", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("regex_findall_index", args, kwargs, []string{"value", "find", "index", "ignorecase"}, pyval.Required, "", int64(0), false)
		if err != nil {
			return nil, err
		}
		l, err := findall([]any{a[0], a[1], a[3]})
		if err != nil {
			return nil, err
		}
		return pyval.GetItem(l, a[2])
	}, false, true, false)
}
