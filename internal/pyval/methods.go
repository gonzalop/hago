package pyval

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// GetAttr looks up attribute name on v. Only the non-mutating methods of
// the built-in types are exposed, matching Jinja's ImmutableSandboxedEnvironment.
func GetAttr(v any, name string) (any, bool) {
	switch x := v.(type) {
	case string:
		return strMethod(x, name)
	case *List:
		return seqMethod(x.Items, name)
	case Tuple:
		return seqMethod(x, name)
	case *Dict:
		return dictMethod(x, name)
	case *Set:
		return setMethod(x, name)
	case float64:
		if name == "is_integer" {
			return method(name, 0, 0, func([]any) (any, error) {
				return !math.IsInf(x, 0) && math.Trunc(x) == x, nil
			}), true
		}
		if name == "real" {
			return x, true
		}
		if name == "imag" {
			return 0.0, true
		}
	case int64:
		switch name {
		case "real", "numerator":
			return x, true
		case "imag":
			return int64(0), true
		case "denominator":
			return int64(1), true
		}
	case Attrer:
		return x.PyGetAttr(name)
	}
	return nil, false
}

// method wraps a positional-only method taking between lo and hi arguments.
func method(name string, lo, hi int, fn func(args []any) (any, error)) *Func {
	return &Func{Name: name, Fn: func(args []any, kwargs []Kwarg) (any, error) {
		if len(kwargs) > 0 {
			return nil, TypeError("%s() takes no keyword arguments", name)
		}
		if len(args) < lo || len(args) > hi {
			if lo == hi {
				return nil, TypeError("%s() takes exactly %d argument(s) (%d given)", name, lo, len(args))
			}
			return nil, TypeError("%s expected at most %d arguments, got %d", name, hi, len(args))
		}
		return fn(args)
	}}
}

func argStr(name string, v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", TypeError("%s() argument must be str, not %s", name, QualName(v))
	}
	return s, nil
}

// optChars returns the chars argument of strip-like methods; ok is false
// when it is absent or None, meaning whitespace.
func optChars(name string, args []any) (chars string, ok bool, err error) {
	if len(args) == 0 || args[0] == nil {
		return "", false, nil
	}
	s, err := argStr(name, args[0])
	return s, true, err
}

func strMethod(s, name string) (any, bool) {
	simple := func(fn func(string) any) (any, bool) {
		return method(name, 0, 0, func([]any) (any, error) { return fn(s), nil }), true
	}
	switch name {
	case "lower":
		return simple(func(s string) any { return strings.ToLower(s) })
	case "upper":
		return simple(func(s string) any { return strings.ToUpper(s) })
	case "casefold":
		return simple(func(s string) any { return strings.ToLower(s) })
	case "swapcase":
		return simple(func(s string) any {
			return strings.Map(func(r rune) rune {
				if unicode.IsUpper(r) {
					return unicode.ToLower(r)
				}
				return unicode.ToUpper(r)
			}, s)
		})
	case "title":
		return simple(func(s string) any { return Title(s) })
	case "capitalize":
		return simple(func(s string) any { return Capitalize(s) })
	case "isdigit", "isnumeric", "isdecimal":
		return simple(func(s string) any { return s != "" && allRunes(s, unicode.IsDigit) })
	case "isalpha":
		return simple(func(s string) any { return s != "" && allRunes(s, unicode.IsLetter) })
	case "isalnum":
		return simple(func(s string) any {
			return s != "" && allRunes(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
		})
	case "isspace":
		return simple(func(s string) any { return s != "" && allRunes(s, unicode.IsSpace) })
	case "islower":
		return simple(func(s string) any { return hasCased(s) && s == strings.ToLower(s) })
	case "isupper":
		return simple(func(s string) any { return hasCased(s) && s == strings.ToUpper(s) })
	case "isascii":
		return simple(func(s string) any { return IsASCII(s) })
	case "strip", "lstrip", "rstrip":
		return method(name, 0, 1, func(args []any) (any, error) {
			chars, ok, err := optChars(name, args)
			if err != nil {
				return nil, err
			}
			return strip(s, name, chars, ok), nil
		}), true
	case "split", "rsplit":
		return &Func{Name: name, Fn: func(args []any, kwargs []Kwarg) (any, error) {
			vals, err := bindArgs(name, args, kwargs, []string{"sep", "maxsplit"}, []any{nil, int64(-1)})
			if err != nil {
				return nil, err
			}
			maxsplit, ok := AsIndex(vals[1])
			if !ok {
				return nil, TypeError("'%s' object cannot be interpreted as an integer", QualName(vals[1]))
			}
			var parts []string
			if vals[0] == nil {
				parts = splitWhitespace(s, maxsplit, name == "rsplit")
			} else {
				sep, err := argStr(name, vals[0])
				if err != nil {
					return nil, err
				}
				if sep == "" {
					return nil, ValueError("empty separator")
				}
				parts = splitSep(s, sep, maxsplit, name == "rsplit")
			}
			return stringsToList(parts), nil
		}}, true
	case "splitlines":
		return method(name, 0, 1, func(args []any) (any, error) {
			keep := len(args) > 0 && Truthy(args[0])
			return stringsToList(splitLines(s, keep)), nil
		}), true
	case "replace":
		return method(name, 2, 3, func(args []any) (any, error) {
			old, err := argStr(name, args[0])
			if err != nil {
				return nil, err
			}
			repl, err := argStr(name, args[1])
			if err != nil {
				return nil, err
			}
			n := -1
			if len(args) == 3 {
				if n, _ = AsIndex(args[2]); n < 0 {
					n = -1
				}
			}
			return strings.Replace(s, old, repl, n), nil
		}), true
	case "startswith", "endswith":
		return method(name, 1, 1, func(args []any) (any, error) {
			check := strings.HasPrefix
			if name == "endswith" {
				check = strings.HasSuffix
			}
			if t, ok := args[0].(Tuple); ok {
				for _, item := range t {
					p, err := argStr(name, item)
					if err != nil {
						return nil, err
					}
					if check(s, p) {
						return true, nil
					}
				}
				return false, nil
			}
			p, ok := args[0].(string)
			if !ok {
				return nil, TypeError("%s first arg must be str or a tuple of str, not %s", name, QualName(args[0]))
			}
			return check(s, p), nil
		}), true
	case "find", "rfind", "index", "rindex", "count":
		return method(name, 1, 1, func(args []any) (any, error) {
			sub, err := argStr(name, args[0])
			if err != nil {
				return nil, err
			}
			var i int
			switch name {
			case "count":
				if sub == "" {
					return int64(utf8.RuneCountInString(s) + 1), nil
				}
				return int64(strings.Count(s, sub)), nil
			case "find", "index":
				i = strings.Index(s, sub)
			default:
				i = strings.LastIndex(s, sub)
			}
			if i < 0 {
				if name == "index" || name == "rindex" {
					return nil, ValueError("substring not found")
				}
				return int64(-1), nil
			}
			return int64(utf8.RuneCountInString(s[:i])), nil
		}), true
	case "join":
		return method(name, 1, 1, func(args []any) (any, error) {
			items, err := ToSlice(args[0])
			if err != nil {
				return nil, err
			}
			parts := make([]string, len(items))
			for i, item := range items {
				p, ok := item.(string)
				if !ok {
					return nil, TypeError("sequence item %d: expected str instance, %s found", i, QualName(item))
				}
				parts[i] = p
			}
			return strings.Join(parts, s), nil
		}), true
	case "zfill":
		return method(name, 1, 1, func(args []any) (any, error) {
			w, ok := AsIndex(args[0])
			if !ok {
				return nil, TypeError("'%s' object cannot be interpreted as an integer", QualName(args[0]))
			}
			n := utf8.RuneCountInString(s)
			if n >= w {
				return s, nil
			}
			if w > maxFormatWidth {
				return nil, Errorf("MemoryError", "zfill width too large")
			}
			sign := ""
			body := s
			if body != "" && (body[0] == '+' || body[0] == '-') {
				sign, body = body[:1], body[1:]
			}
			return sign + strings.Repeat("0", w-n) + body, nil
		}), true
	case "center", "ljust", "rjust":
		return method(name, 1, 2, func(args []any) (any, error) {
			w, ok := AsIndex(args[0])
			if !ok {
				return nil, TypeError("'%s' object cannot be interpreted as an integer", QualName(args[0]))
			}
			if w > maxFormatWidth {
				return nil, Errorf("MemoryError", "%s width too large", name)
			}
			fill := " "
			if len(args) == 2 {
				f, ok := args[1].(string)
				if !ok || utf8.RuneCountInString(f) != 1 {
					return nil, TypeError("The fill character must be exactly one character long")
				}
				fill = f
			}
			return Justify(s, name, w, fill), nil
		}), true
	case "partition", "rpartition":
		return method(name, 1, 1, func(args []any) (any, error) {
			sep, err := argStr(name, args[0])
			if err != nil {
				return nil, err
			}
			if sep == "" {
				return nil, ValueError("empty separator")
			}
			i := strings.Index(s, sep)
			if name == "rpartition" {
				i = strings.LastIndex(s, sep)
			}
			if i < 0 {
				if name == "rpartition" {
					return Tuple{"", "", s}, nil
				}
				return Tuple{s, "", ""}, nil
			}
			return Tuple{s[:i], sep, s[i+len(sep):]}, nil
		}), true
	case "removeprefix", "removesuffix":
		return method(name, 1, 1, func(args []any) (any, error) {
			a, err := argStr(name, args[0])
			if err != nil {
				return nil, err
			}
			if name == "removeprefix" {
				return strings.TrimPrefix(s, a), nil
			}
			return strings.TrimSuffix(s, a), nil
		}), true
	case "format":
		return &Func{Name: name, Fn: func(args []any, kwargs []Kwarg) (any, error) {
			return StrFormat(s, args, kwargs)
		}}, true
	}
	return nil, false
}

func allRunes(s string, fn func(rune) bool) bool {
	for _, r := range s {
		if !fn(r) {
			return false
		}
	}
	return true
}

func hasCased(s string) bool {
	for _, r := range s {
		if unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) {
			return true
		}
	}
	return false
}

// Title implements str.title().
func Title(s string) string {
	var b strings.Builder
	prevCased := false
	for _, r := range s {
		cased := unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r)
		if prevCased {
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(unicode.ToTitle(r))
		}
		prevCased = cased
	}
	return b.String()
}

// Capitalize implements str.capitalize().
func Capitalize(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToTitle(r)) + strings.ToLower(s[size:])
}

// Justify implements center/ljust/rjust.
func Justify(s, how string, width int, fill string) string {
	n := utf8.RuneCountInString(s)
	if n >= width {
		return s
	}
	pad := width - n
	switch how {
	case "ljust":
		return s + strings.Repeat(fill, pad)
	case "rjust":
		return strings.Repeat(fill, pad) + s
	}
	left := pad / 2
	if pad%2 == 1 && width%2 == 1 {
		left++
	}
	return strings.Repeat(fill, left) + s + strings.Repeat(fill, pad-left)
}

// IsSpace reports whether r is whitespace under Python's str.strip / str.split.
func IsSpace(r rune) bool {
	return unicode.IsSpace(r) || r == 0x1c || r == 0x1d || r == 0x1e || r == 0x1f
}

func strip(s, how, chars string, custom bool) string {
	cut := IsSpace
	if custom {
		cut = func(r rune) bool { return strings.ContainsRune(chars, r) }
	}
	if how != "rstrip" {
		s = strings.TrimLeftFunc(s, cut)
	}
	if how != "lstrip" {
		s = strings.TrimRightFunc(s, cut)
	}
	return s
}

func stringsToList(parts []string) *List {
	items := make([]any, len(parts))
	for i, p := range parts {
		items[i] = p
	}
	return &List{Items: items}
}

func splitWhitespace(s string, maxsplit int, fromRight bool) []string {
	if !fromRight {
		var out []string
		for {
			s = strings.TrimLeftFunc(s, IsSpace)
			if s == "" {
				return out
			}
			if maxsplit >= 0 && len(out) == maxsplit {
				return append(out, s)
			}
			i := strings.IndexFunc(s, IsSpace)
			if i < 0 {
				return append(out, s)
			}
			out = append(out, s[:i])
			s = s[i:]
		}
	}
	var out []string
	for {
		s = strings.TrimRightFunc(s, IsSpace)
		if s == "" {
			break
		}
		if maxsplit >= 0 && len(out) == maxsplit {
			out = append(out, s)
			break
		}
		i := strings.LastIndexFunc(s, IsSpace)
		if i < 0 {
			out = append(out, s)
			break
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		out = append(out, s[i+size:])
		s = s[:i]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func splitSep(s, sep string, maxsplit int, fromRight bool) []string {
	if maxsplit < 0 {
		return strings.Split(s, sep)
	}
	if !fromRight {
		return strings.SplitN(s, sep, maxsplit+1)
	}
	var out []string
	for len(out) < maxsplit {
		i := strings.LastIndex(s, sep)
		if i < 0 {
			break
		}
		out = append(out, s[i+len(sep):])
		s = s[:i]
	}
	out = append(out, s)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func splitLines(s string, keep bool) []string {
	var out []string
	for s != "" {
		i := strings.IndexAny(s, "\n\r\v\f\x1c\x1d\x1e\u0085  ")
		if i < 0 {
			out = append(out, s)
			break
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
			size = 2
		}
		if keep {
			out = append(out, s[:i+size])
		} else {
			out = append(out, s[:i])
		}
		s = s[i+size:]
	}
	return out
}

func seqMethod(items []any, name string) (any, bool) {
	switch name {
	case "index":
		return method(name, 1, 1, func(args []any) (any, error) {
			for i, item := range items {
				if Equal(item, args[0]) {
					return int64(i), nil
				}
			}
			return nil, ValueError("%s is not in list", Repr(args[0]))
		}), true
	case "count":
		return method(name, 1, 1, func(args []any) (any, error) {
			n := int64(0)
			for _, item := range items {
				if Equal(item, args[0]) {
					n++
				}
			}
			return n, nil
		}), true
	case "copy":
		return method(name, 0, 0, func([]any) (any, error) {
			return &List{Items: append([]any(nil), items...)}, nil
		}), true
	}
	return nil, false
}

// DictView is the result of dict.keys(), values() and items().
type DictView struct {
	Kind  string // "keys", "values" or "items"
	Items []any
}

// PyType implements Typer.
func (v *DictView) PyType() string { return "dict_" + v.Kind }

// PyRepr implements Reprer.
func (v *DictView) PyRepr() string { return "dict_" + v.Kind + "([" + reprJoin(v.Items) + "])" }

// PyLen implements Lener.
func (v *DictView) PyLen() int { return len(v.Items) }

// PyIter implements Iterable.
func (v *DictView) PyIter(yield func(any) bool) error {
	for _, item := range v.Items {
		if !yield(item) {
			break
		}
	}
	return nil
}

// PyContains implements Container.
func (v *DictView) PyContains(item any) (bool, error) {
	return containsSlice(v.Items, item), nil
}

func dictMethod(d *Dict, name string) (any, bool) {
	switch name {
	case "get":
		return method(name, 1, 2, func(args []any) (any, error) {
			if _, err := Key(args[0]); err != nil {
				return nil, err
			}
			if v, ok := d.Get(args[0]); ok {
				return v, nil
			}
			if len(args) == 2 {
				return args[1], nil
			}
			return nil, nil
		}), true
	case "keys":
		return method(name, 0, 0, func([]any) (any, error) {
			return &DictView{"keys", append([]any(nil), d.keys...)}, nil
		}), true
	case "values":
		return method(name, 0, 0, func([]any) (any, error) {
			return &DictView{"values", append([]any(nil), d.vals...)}, nil
		}), true
	case "items":
		return method(name, 0, 0, func([]any) (any, error) {
			items := make([]any, len(d.keys))
			for i := range d.keys {
				items[i] = Tuple{d.keys[i], d.vals[i]}
			}
			return &DictView{"items", items}, nil
		}), true
	case "copy":
		return method(name, 0, 0, func([]any) (any, error) { return d.Copy(), nil }), true
	}
	return nil, false
}

var setMethodOps = map[string]string{
	"union":                "|",
	"intersection":         "&",
	"difference":           "-",
	"symmetric_difference": "^",
}

func setMethod(s *Set, name string) (any, bool) {
	if op, ok := setMethodOps[name]; ok {
		return &Func{Name: name, Fn: func(args []any, _ []Kwarg) (any, error) {
			out := s
			for _, a := range args {
				items, err := ToSlice(a)
				if err != nil {
					return nil, err
				}
				other, err := NewSet(items...)
				if err != nil {
					return nil, err
				}
				out = setOp(op, out, other)
			}
			if out == s {
				out = setOp("|", s, &Set{d: Dict{idx: map[any]int{}}})
			}
			return out, nil
		}}, true
	}
	switch name {
	case "issubset", "issuperset", "isdisjoint":
		return method(name, 1, 1, func(args []any) (any, error) {
			items, err := ToSlice(args[0])
			if err != nil {
				return nil, err
			}
			other, err := NewSet(items...)
			if err != nil {
				return nil, err
			}
			a, b := s, other
			if name == "issuperset" {
				a, b = other, s
			}
			for _, item := range a.Items() {
				in := b.Has(item)
				if name == "isdisjoint" && in {
					return false, nil
				}
				if name != "isdisjoint" && !in {
					return false, nil
				}
			}
			return true, nil
		}), true
	case "copy":
		return method(name, 0, 0, func([]any) (any, error) { return setOp("|", s, &Set{d: Dict{idx: map[any]int{}}}), nil }), true
	}
	return nil, false
}

// bindArgs matches positional and keyword arguments to named parameters,
// filling defaults. It reports Python-style TypeErrors.
func bindArgs(fn string, args []any, kwargs []Kwarg, names []string, defaults []any) ([]any, error) {
	if len(args) > len(names) {
		return nil, TypeError("%s() takes at most %d arguments (%d given)", fn, len(names), len(args))
	}
	out := make([]any, len(names))
	set := make([]bool, len(names))
	for i, a := range args {
		out[i], set[i] = a, true
	}
	for _, kw := range kwargs {
		found := false
		for i, n := range names {
			if n == kw.Name {
				if set[i] {
					return nil, TypeError("%s() got multiple values for argument '%s'", fn, n)
				}
				out[i], set[i], found = kw.Value, true, true
			}
		}
		if !found {
			return nil, TypeError("%s() got an unexpected keyword argument '%s'", fn, kw.Name)
		}
	}
	for i := range names {
		if set[i] {
			continue
		}
		if i >= len(defaults) || defaults[i] == required {
			return nil, TypeError("%s() missing required argument '%s' (pos %d)", fn, names[i], i+1)
		}
		out[i] = defaults[i]
	}
	return out, nil
}

type requiredMarker struct{}

// required marks a parameter without default in BindArgs.
var required any = requiredMarker{}

// Required marks a parameter without a default value in BindArgs.
var Required = required

// BindArgs is the exported form of bindArgs for filter and function
// implementations: defaults[i] == Required means the parameter is mandatory.
func BindArgs(fn string, args []any, kwargs []Kwarg, names []string, defaults []any) ([]any, error) {
	return bindArgs(fn, args, kwargs, names, defaults)
}
