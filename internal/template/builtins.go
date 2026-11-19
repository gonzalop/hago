package template

import (
	"math/big"
	"strings"
	"unicode"

	"github.com/gonzalop/hago/internal/pyval"
)

func registerBuiltinGlobals(e *Env) {
	e.Globals["range"] = &pyval.Func{Name: "range", Fn: globalRange}
	e.Globals["lipsum"] = &pyval.Func{Name: "generate_lorem_ipsum", Fn: func([]any, []pyval.Kwarg) (any, error) {
		return "Lorem ipsum dolor sit amet, consectetur adipiscing elit.", nil
	}}
	e.Globals["dict"] = &pyval.Func{Name: "dict", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
		d := pyval.NewDict()
		if len(args) > 1 {
			return nil, pyval.TypeError("dict expected at most 1 argument, got %d", len(args))
		}
		if len(args) == 1 {
			if err := dictUpdate(d, args[0]); err != nil {
				return nil, err
			}
		}
		for _, k := range kwargs {
			_ = d.Set(k.Name, k.Value)
		}
		return d, nil
	}}
	e.Globals["namespace"] = &pyval.Func{Name: "namespace", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
		ns := &Namespace{attrs: pyval.NewDict()}
		for _, a := range args {
			if err := dictUpdate(ns.attrs, a); err != nil {
				return nil, err
			}
		}
		for _, k := range kwargs {
			_ = ns.attrs.Set(k.Name, k.Value)
		}
		return ns, nil
	}}
	e.Globals["cycler"] = &pyval.Func{Name: "cycler", Fn: func(args []any, _ []pyval.Kwarg) (any, error) {
		if len(args) == 0 {
			return nil, pyval.Errorf("RuntimeError", "at least one item has to be provided")
		}
		return &cycler{items: args}, nil
	}}
	e.Globals["joiner"] = &pyval.Func{Name: "joiner", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
		v, err := pyval.BindArgs("joiner", args, kwargs, []string{"sep"}, []any{", "})
		if err != nil {
			return nil, err
		}
		return &joiner{sep: pyval.Str(v[0])}, nil
	}}
}

// dictUpdate implements dict(x) / dict.update(x) for a mapping or an
// iterable of pairs.
func dictUpdate(d *pyval.Dict, src any) error {
	if m, ok := src.(*pyval.Dict); ok {
		for i := range m.Len() {
			k, v := m.At(i)
			_ = d.Set(k, v)
		}
		return nil
	}
	items, err := pyval.ToSlice(src)
	if err != nil {
		return err
	}
	for i, item := range items {
		pair, err := pyval.ToSlice(item)
		if err != nil {
			return pyval.TypeError("cannot convert dictionary update sequence element #%d to a sequence", i)
		}
		if len(pair) != 2 {
			return pyval.ValueError("dictionary update sequence element #%d has length %d; 2 is required", i, len(pair))
		}
		if err := d.Set(pair[0], pair[1]); err != nil {
			return err
		}
	}
	return nil
}

func globalRange(args []any, kwargs []pyval.Kwarg) (any, error) {
	if len(kwargs) > 0 {
		return nil, pyval.TypeError("range() takes no keyword arguments")
	}
	if len(args) == 0 || len(args) > 3 {
		return nil, pyval.TypeError("range expected at most 3 arguments, got %d", len(args))
	}
	ints := make([]int64, len(args))
	for i, a := range args {
		v, ok := toInt64(a)
		if !ok {
			if _, isBig := a.(*big.Int); isBig {
				return nil, pyval.Errorf("OverflowError", "Range too big. The sandbox blocks ranges larger than MAX_RANGE (%d).", maxRange)
			}
			return nil, pyval.TypeError("'%s' object cannot be interpreted as an integer", pyval.QualName(a))
		}
		ints[i] = v
	}
	r := Range{Step: 1}
	switch len(ints) {
	case 1:
		r.Stop = ints[0]
	case 2:
		r.Start, r.Stop = ints[0], ints[1]
	default:
		r.Start, r.Stop, r.Step = ints[0], ints[1], ints[2]
		if r.Step == 0 {
			return nil, pyval.ValueError("range() arg 3 must not be zero")
		}
	}
	if r.Len() > maxRange {
		return nil, pyval.Errorf("OverflowError", "Range too big. The sandbox blocks ranges larger than MAX_RANGE (%d).", maxRange)
	}
	return r, nil
}

func registerBuiltinTests(e *Env) {
	t := e.Tests
	one := func(fn func(v any) bool) TestFunc {
		return func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) { return fn(v), nil }
	}
	arg := func(name string, fn func(r *Renderer, v, other any) (bool, error)) TestFunc {
		return func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (bool, error) {
			a, err := pyval.BindArgs(name, args, kwargs, []string{"other"}, []any{pyval.Required})
			if err != nil {
				return false, err
			}
			return fn(r, v, a[0])
		}
	}
	cmp := func(op string) func(r *Renderer, v, other any) (bool, error) {
		return func(r *Renderer, v, other any) (bool, error) { return r.Compare(op, v, other) }
	}
	isUndef := func(v any) bool { _, ok := v.(*Undefined); return ok }
	t["defined"] = one(func(v any) bool { return !isUndef(v) })
	t["undefined"] = one(isUndef)
	t["none"] = one(func(v any) bool { return v == nil })
	t["boolean"] = one(func(v any) bool { _, ok := v.(bool); return ok })
	t["true"] = one(func(v any) bool { return v == true })
	t["false"] = one(func(v any) bool { return v == false })
	t["integer"] = one(pyval.IsInt)
	t["float"] = one(func(v any) bool { _, ok := v.(float64); return ok })
	t["number"] = one(pyval.IsNumber)
	t["string"] = one(func(v any) bool { _, ok := pyval.AsStr(v); return ok })
	t["mapping"] = one(func(v any) bool {
		switch v.(type) {
		case *pyval.Dict, *Namespace:
			return true
		}
		_, ok := v.(interface{ IsMapping() bool })
		return ok
	})
	t["sequence"] = one(func(v any) bool {
		if isUndef(v) {
			return false
		}
		_, err := pyval.Len(v)
		if err != nil {
			return false
		}
		_, sub := v.(pyval.Itemer)
		switch v.(type) {
		case string, *pyval.List, pyval.Tuple, *pyval.Dict, *pyval.Set:
			return true
		}
		return sub
	})
	t["iterable"] = one(func(v any) bool {
		if isUndef(v) {
			return true
		}
		switch v.(type) {
		case string, *pyval.List, pyval.Tuple, *pyval.Dict, *pyval.Set, pyval.Iterable:
			return true
		}
		return false
	})
	t["callable"] = one(func(v any) bool { _, ok := v.(pyval.Callable); return ok })
	t["escaped"] = one(func(any) bool { return false })
	t["lower"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
		s, err := r.Str(v)
		return s == strings.ToLower(s), err
	}
	t["upper"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
		s, err := r.Str(v)
		return s == strings.ToUpper(s), err
	}
	parity := func(want int64) TestFunc {
		return func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
			m, err := pyval.Binary("%", v, int64(2))
			if err != nil {
				return false, err
			}
			return pyval.Equal(m, want), nil
		}
	}
	t["odd"] = parity(1)
	t["even"] = parity(0)
	t["divisibleby"] = func(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (bool, error) {
		a, err := pyval.BindArgs("divisibleby", args, kwargs, []string{"num"}, []any{pyval.Required})
		if err != nil {
			return false, err
		}
		m, err := pyval.Binary("%", v, a[0])
		if err != nil {
			return false, err
		}
		return pyval.Equal(m, int64(0)), nil
	}
	for _, names := range [][]string{{"==", "eq", "equalto"}, {"!=", "ne"}, {"<", "lt", "lessthan"}, {"<=", "le"}, {">", "gt", "greaterthan"}, {">=", "ge"}} {
		f := arg(names[1], cmp(names[0]))
		for _, n := range names {
			t[n] = f
		}
	}
	t["in"] = arg("in", func(r *Renderer, v, seq any) (bool, error) { return r.Compare("in", v, seq) })
	t["sameas"] = arg("sameas", func(_ *Renderer, v, other any) (bool, error) { return sameAs(v, other), nil })
	t["filter"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
		s, ok := v.(string)
		_, found := r.env.Filters[s]
		return ok && found, nil
	}
	t["test"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
		s, ok := v.(string)
		_, found := r.env.Tests[s]
		return ok && found, nil
	}
}

// sameAs approximates Python's "is": singletons and identical references.
func sameAs(a, b any) bool {
	switch x := a.(type) {
	case nil, bool:
		return a == b
	case *pyval.List, *pyval.Dict, *pyval.Set:
		return a == b
	case int64:
		// CPython caches small ints.
		y, ok := b.(int64)
		return ok && x == y && x >= -5 && x <= 256
	case string:
		return pyval.Equal(a, b) && isIdentifier(x)
	}
	return identicalValues(a, b)
}

func isIdentifier(s string) bool {
	for i, r := range s {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

func identicalValues(a, b any) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}
