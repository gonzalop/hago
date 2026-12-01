package template

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/pyval"
)

// isCollection is isinstance(v, Iterable) and not isinstance(v, str).
func isCollection(v any) bool {
	_, isStr := v.(string)
	return !isStr && isIterable(v)
}

// toPySet is set(v).
func toPySet(v any) (*pyval.Set, error) {
	items, err := pyval.ToSlice(v)
	if err != nil {
		return nil, err
	}
	return pyval.NewSet(items...)
}

// registerCollection is the collection extension
// (helpers/template/extensions/collection.py).
func registerCollection(e *Env) {
	e.define("flatten", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("flatten", args, kwargs, []string{"value", "levels"}, pyval.Required, nil)
		if err != nil {
			return nil, err
		}
		levels := -1
		if a[1] != nil {
			n, ok := pyval.AsIndex(a[1])
			if !ok {
				return nil, pyval.TypeError("'>=' not supported between instances of '%s' and 'int'", pyval.TypeName(a[1]))
			}
			levels = n
		}
		out, err := flatten(a[0], levels)
		if err != nil {
			return nil, err
		}
		return pyval.NewList(out...), nil
	}, true, true, false)

	e.define("shuffle", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		var seed any
		for _, k := range kwargs {
			if k.Name != "seed" {
				return nil, pyval.TypeError("shuffle() got an unexpected keyword argument '%s'", k.Name)
			}
			seed = k.Value
		}
		if len(args) == 0 {
			return nil, pyval.TypeError("shuffle expected at least 1 argument, got 0")
		}
		var items []any
		switch {
		case isCollection(args[0]):
			s, err := pyval.ToSlice(args[0])
			if err != nil {
				return nil, err
			}
			items = append([]any(nil), s...)
			if len(args) > 1 && seed == nil {
				seed = args[1]
			}
		case len(args) == 1:
			return nil, pyval.TypeError("'%s' object is not iterable", pyval.TypeName(args[0]))
		default:
			items = append([]any(nil), args...)
		}
		if seed == nil {
			rand.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
			return pyval.NewList(items...), nil
		}
		mt, err := newPyRandom(seed)
		if err != nil {
			return nil, err
		}
		mt.shuffle(items)
		return pyval.NewList(items...), nil
	}, true, true, false)

	setOp := func(name string, op func(a, b *pyval.Set) []any) {
		e.define(name, func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, []string{"value", "other"}, pyval.Required, pyval.Required)
			if err != nil {
				return nil, err
			}
			sets := make([]*pyval.Set, 2)
			for i, v := range a {
				if !isCollection(v) {
					return nil, pyval.TypeError("%s expected a list, got %s", name, pyval.TypeName(v))
				}
				if sets[i], err = toPySet(v); err != nil {
					return nil, err
				}
			}
			return pyval.NewList(op(sets[0], sets[1])...), nil
		}, true, true, false)
	}
	minus := func(a, b *pyval.Set) []any {
		var out []any
		for _, x := range a.Items() {
			if !b.Has(x) {
				out = append(out, x)
			}
		}
		return out
	}
	setOp("intersect", func(a, b *pyval.Set) []any {
		var out []any
		for _, x := range a.Items() {
			if b.Has(x) {
				out = append(out, x)
			}
		}
		return out
	})
	setOp("difference", minus)
	setOp("union", func(a, b *pyval.Set) []any {
		return append(append([]any(nil), a.Items()...), minus(b, a)...)
	})
	setOp("symmetric_difference", func(a, b *pyval.Set) []any {
		return append(minus(a, b), minus(b, a)...)
	})

	e.define("set", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("to_set", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		return toPySet(a[0])
	}, true, false, false)
	e.define("tuple", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("to_tuple", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		items, err := pyval.ToSlice(a[0])
		if err != nil {
			return nil, err
		}
		return append(pyval.Tuple{}, items...), nil
	}, true, false, false)

	typeTest := func(name string, is func(any) bool) {
		e.define(name, func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind("is_"+name, args, kwargs, []string{"value"}, pyval.Required)
			if err != nil {
				return nil, err
			}
			return is(a[0]), nil
		}, false, false, true)
	}
	typeTest("list", func(v any) bool { _, ok := v.(*pyval.List); return ok })
	typeTest("set", func(v any) bool { _, ok := v.(*pyval.Set); return ok })
	typeTest("tuple", func(v any) bool { _, ok := v.(pyval.Tuple); return ok })
}

// flatten is CollectionExtension.flatten; levels < 0 is None.
func flatten(v any, levels int) ([]any, error) {
	return flattenDepth(v, levels, 0)
}

func flattenDepth(v any, levels, depth int) ([]any, error) {
	if depth > maxCallDepth {
		return nil, pyval.Errorf("RecursionError", "maximum recursion depth exceeded")
	}
	if !isCollection(v) {
		return nil, pyval.TypeError("flatten expected a list, got %s", pyval.TypeName(v))
	}
	items, err := pyval.ToSlice(v)
	if err != nil {
		return nil, err
	}
	var out []any
	for _, item := range items {
		if !isCollection(item) || levels == 0 {
			out = append(out, item)
			continue
		}
		next := -1
		if levels > 0 {
			next = levels - 1
		}
		sub, err := flattenDepth(item, next, depth+1)
		if err != nil {
			return nil, err
		}
		out = append(out, sub...)
	}
	return out, nil
}

// registerFunctional is the functional extension
// (helpers/template/extensions/functional.py), minus its random filter:
// Jinja's own picks a random item the same way.
func registerFunctional(e *Env) {
	e.define("apply", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if len(args) < 2 {
			return nil, pyval.TypeError("FunctionalExtension.apply() missing required positional arguments")
		}
		return r.Call(args[1], append([]any{args[0]}, args[2:]...), kwargs)
	}, true, true, true)

	e.define("as_function", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("as_function", args, kwargs, []string{"macro"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		m, ok := a[0].(*macro)
		if !ok {
			return nil, pyval.Errorf("AttributeError", "'%s' object has no attribute 'name'", pyval.TypeName(a[0]))
		}
		name := strings.TrimPrefix(m.name, "macro_")
		return &pyval.Func{Name: name, Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
			var ret any
			returns := &pyval.Func{Name: "returns", Fn: func(a []any, _ []pyval.Kwarg) (any, error) {
				if len(a) != 1 {
					return nil, pyval.TypeError("returns() takes 1 positional argument but %d were given", len(a))
				}
				ret = a[0]
				return ret, nil
			}}
			kw := append(append([]pyval.Kwarg(nil), kwargs...), pyval.Kwarg{Name: "returns", Value: returns})
			if _, err := m.PyCall(args, kw); err != nil {
				return nil, err
			}
			return ret, nil
		}}, nil
	}, true, true, false)

	e.define("iif", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("iif", args, kwargs, []string{"value", "if_true", "if_false", "if_none"}, pyval.Required, true, false, missing)
		if err != nil {
			return nil, err
		}
		if a[0] == nil && a[3] != missing {
			return a[3], nil
		}
		if pyval.Truthy(a[0]) {
			return a[1], nil
		}
		return a[2], nil
	}, true, true, false)

	e.define("merge_response", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("merge_response", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		return mergeResponse(a[0])
	}, true, false, false)

	e.define("combine", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		recursive := false
		for _, k := range kwargs {
			if k.Name != "recursive" {
				return nil, pyval.TypeError("FunctionalExtension.combine() got an unexpected keyword argument '%s'", k.Name)
			}
			recursive = pyval.Truthy(k.Value)
		}
		if len(args) == 0 {
			return nil, pyval.TypeError("combine expected at least 1 argument, got 0")
		}
		return combine(args, recursive)
	}, true, true, false)

	e.define("typeof", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("typeof", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		return pyval.TypeName(a[0]), nil
	}, true, true, false)

	e.define("is_defined", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("fail_when_undefined", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		if u, ok := a[0].(*Undefined); ok {
			return nil, u.failLogged()
		}
		return a[0], nil
	}, false, true, false)

	e.define("zip", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		strict := false
		for _, k := range kwargs {
			if k.Name != "strict" {
				return nil, pyval.TypeError("zip() got an unexpected keyword argument '%s'", k.Name)
			}
			strict = pyval.Truthy(k.Value)
		}
		cols := make([][]any, len(args))
		n := -1
		for i, a := range args {
			items, err := pyval.ToSlice(a)
			if err != nil {
				return nil, err
			}
			cols[i] = items
			if n < 0 || len(items) < n {
				n = len(items)
			}
		}
		if strict && len(cols) > 1 {
			want := len(cols[0])
			for i := 1; i < len(cols); i++ {
				if len(cols[i]) != want {
					cmp := "shorter"
					if len(cols[i]) > want {
						cmp = "longer"
					}
					if i == 1 {
						return nil, pyval.ValueError("zip() argument 2 is %s than argument 1", cmp)
					}
					return nil, pyval.ValueError("zip() argument %d is %s than arguments 1-%d", i+1, cmp, i)
				}
			}
		}
		out := make([]any, max(n, 0))
		for j := range out {
			t := make(pyval.Tuple, len(cols))
			for i := range cols {
				t[i] = cols[i][j]
			}
			out[j] = t
		}
		return newGenerator("zip object", out), nil
	}, true, false, false)

	e.define("ord", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("ord", args, kwargs, []string{"c"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		s, ok := a[0].(string)
		if !ok {
			return nil, pyval.TypeError("ord() expected string of length 1, but %s found", pyval.TypeName(a[0]))
		}
		if n := utf8.RuneCountInString(s); n != 1 {
			return nil, pyval.TypeError("ord() expected a character, but string of length %d found", n)
		}
		c, _ := utf8.DecodeRuneInString(s)
		return int64(c), nil
	}, false, true, false)

	e.define("contains", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("contains", args, kwargs, []string{"a", "b"}, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		return pyval.Contains(a[0], a[1])
	}, false, true, true)
}

// mergeResponse is FunctionalExtension.merge_response.
func mergeResponse(v any) (any, error) {
	notDict := pyval.TypeError("Response is not a dictionary")
	value, ok := v.(*pyval.Dict)
	if !ok {
		return nil, notDict
	}
	out := pyval.NewList()
	for i := range value.Len() {
		entityID, er := value.At(i)
		resp, ok := er.(*pyval.Dict)
		if !ok {
			return nil, notDict
		}
		alreadyHas := pyval.ValueError("Response dictionary already contains key 'entity_id'")
		if resp.Len() == 1 {
			key, list := resp.At(0)
			if l, ok := list.(*pyval.List); ok {
				for _, item := range l.Items {
					d, ok := item.(*pyval.Dict)
					if !ok {
						cp, err := deepCopy(item, 0)
						if err != nil {
							return nil, err
						}
						out.Items = append(out.Items, cp)
						continue
					}
					if _, has := d.GetStr("entity_id"); has {
						return nil, alreadyHas
					}
					cp, err := deepCopy(d, 0)
					if err != nil {
						return nil, err
					}
					c := cp.(*pyval.Dict)
					_ = c.Set("entity_id", entityID)
					_ = c.Set("value_key", key)
					out.Items = append(out.Items, c)
				}
				continue
			}
		}
		if _, has := resp.GetStr("entity_id"); has {
			return nil, alreadyHas
		}
		cp, err := deepCopy(resp, 0)
		if err != nil {
			return nil, err
		}
		c := cp.(*pyval.Dict)
		_ = c.Set("entity_id", entityID)
		out.Items = append(out.Items, c)
	}
	return out, nil
}

// deepCopy copies the lists and dicts in v.
func deepCopy(v any, depth int) (any, error) {
	if depth > maxCallDepth {
		return nil, pyval.Errorf("RecursionError", "maximum recursion depth exceeded")
	}
	switch v := v.(type) {
	case *pyval.List:
		out := make([]any, len(v.Items))
		for i, x := range v.Items {
			cp, err := deepCopy(x, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = cp
		}
		return pyval.NewList(out...), nil
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range v.Len() {
			k, x := v.At(i)
			cp, err := deepCopy(x, depth+1)
			if err != nil {
				return nil, err
			}
			_ = out.Set(k, cp)
		}
		return out, nil
	}
	return v, nil
}

// combine is FunctionalExtension.combine.
func combine(args []any, recursive bool) (*pyval.Dict, error) {
	return combineDepth(args, recursive, 0)
}

func combineDepth(args []any, recursive bool, depth int) (*pyval.Dict, error) {
	if depth > maxCallDepth {
		return nil, pyval.Errorf("RecursionError", "maximum recursion depth exceeded")
	}
	out := pyval.NewDict()
	for _, arg := range args {
		d, ok := arg.(*pyval.Dict)
		if !ok {
			return nil, pyval.TypeError("combine expected a dict, got %s", pyval.TypeName(arg))
		}
		for i := range d.Len() {
			k, v := d.At(i)
			if recursive {
				prev, _ := out.Get(k)
				pd, ok1 := prev.(*pyval.Dict)
				vd, ok2 := v.(*pyval.Dict)
				if ok1 && ok2 {
					merged, err := combineDepth([]any{pd, vd}, true, depth+1)
					if err != nil {
						return nil, err
					}
					v = merged
				}
			}
			if err := out.Set(k, v); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// registerSerialization is the serialization extension
// (helpers/template/extensions/serialization.py).
func registerSerialization(e *Env) {
	e.define("pack", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("struct_pack", args, kwargs, []string{"value", "format_string"}, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		format, _ := a[1].(string)
		b, err := structPack(format, a[0])
		if err != nil {
			if pe, ok := err.(*pyval.Error); !ok || pe.Kind != "error" {
				return nil, err
			}
			r.env.logWarn(fmt.Sprintf("Template warning: 'pack' unable to pack object '%s' with type '%s' and format_string '%s' see https://docs.python.org/3/library/struct.html for more information", pyval.Str(a[0]), pyval.TypeName(a[0]), pyval.Str(a[1])))
			return nil, nil
		}
		return b, nil
	}, true, true, false)

	e.define("unpack", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("struct_unpack", args, kwargs, []string{"value", "format_string", "offset"}, pyval.Required, pyval.Required, int64(0))
		if err != nil {
			return nil, err
		}
		format, _ := a[1].(string)
		offset, ok := pyval.AsIndex(a[2])
		if !ok {
			return nil, pyval.TypeError("'%s' object cannot be interpreted as an integer", pyval.TypeName(a[2]))
		}
		t, err := structUnpackFrom(format, a[0], offset)
		if err != nil {
			if pe, ok := err.(*pyval.Error); !ok || pe.Kind != "error" {
				return nil, err
			}
			r.env.logWarn(fmt.Sprintf("Template warning: 'unpack' unable to unpack object '%s' with format_string '%s' and offset %s see https://docs.python.org/3/library/struct.html for more information", pyval.Str(a[0]), pyval.Str(a[1]), pyval.Str(a[2])))
			return nil, nil
		}
		if len(t) == 0 {
			return nil, pyval.Errorf("IndexError", "tuple index out of range")
		}
		return t[0], nil
	}, true, true, false)

	e.define("from_json", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("from_json", args, kwargs, []string{"value", "default"}, pyval.Required, missing)
		if err != nil {
			return nil, err
		}
		var data []byte
		switch v := a[0].(type) {
		case string:
			data = []byte(v)
		case pyval.Bytes:
			data = v
		}
		if data != nil {
			if v, err := pyval.FromJSON(data); err == nil {
				return v, nil
			}
		}
		if a[1] == missing {
			return nil, r.NoDefault("from_json", a[0])
		}
		return a[1], nil
	}, false, true, false)

	e.define("to_json", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("to_json", args, kwargs, []string{"value", "ensure_ascii", "pretty_print", "sort_keys"}, pyval.Required, false, false, false)
		if err != nil {
			return nil, err
		}
		indent := -1
		if pyval.Truthy(a[2]) {
			indent = 2
		}
		o := pyval.JSONOptions{Indent: indent, SortKeys: pyval.Truthy(a[3])}
		if pyval.Truthy(a[1]) {
			o.EnsureASCII, o.StrKeys = true, true
			return pyval.JSONDumps(a[0], o)
		}
		o.Orjson, o.PassthroughDatetime = true, true
		o.Default = func(v any) (any, error) {
			// orjson prints the C type name: module-qualified for the
			// datetime types, bare for builtins.
			name := pyval.TypeName(v)
			switch name {
			case "datetime", "date", "time", "timedelta", "timezone":
				name = "datetime." + name
			}
			return nil, pyval.TypeError("Type is not JSON serializable: %s", name)
		}
		return pyval.JSONDumps(a[0], o)
	}, false, true, false)

	e.define("from_hex", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("from_hex", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		return fromHex(a[0])
	}, false, true, false)
}
