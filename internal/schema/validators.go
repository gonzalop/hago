package schema

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/gonzalop/hago/internal/pyval"
)

// Validator validates and converts a value.
type Validator func(v any) (any, error)

// IsDict is probatio's bare dict type check.
func IsDict(v any) (any, error) {
	if _, ok := v.(*pyval.Dict); !ok {
		return nil, Errorf("expected dict")
	}
	return v, nil
}

// IsList is probatio's bare list type check.
func IsList(v any) (any, error) {
	if _, ok := v.(*pyval.List); !ok {
		return nil, Errorf("expected list")
	}
	return v, nil
}

// DictSchema adapts a mapping validator to a dict-to-dict service schema; nil
// stays nil, and a nil input dict is treated as an empty dict.
func DictSchema(v Validator) func(*pyval.Dict) (*pyval.Dict, error) {
	if v == nil {
		return nil
	}
	return func(d *pyval.Dict) (*pyval.Dict, error) {
		if d == nil {
			d = pyval.NewDict()
		}
		out, err := v(d)
		if err != nil {
			return nil, err
		}
		return out.(*pyval.Dict), nil
	}
}

// All runs the validators in sequence (probatio.All).
func All(vs ...Validator) Validator {
	return func(v any) (any, error) {
		var err error
		for _, f := range vs {
			if v, err = f(v); err != nil {
				return nil, err
			}
		}
		return v, nil
	}
}

// Any returns the result of the first validator that accepts the value;
// otherwise the error with the deepest path (the first among equals).
func Any(vs ...Validator) Validator {
	return func(v any) (any, error) {
		var best *Invalid
		for _, f := range vs {
			out, err := f(v)
			if err == nil {
				return out, nil
			}
			iv := asInvalid(err)
			if best == nil || len(iv.Path) > len(best.Path) {
				best = iv
			}
		}
		return nil, best
	}
}

// Literal accepts a value equal to want (Python ==), returning the value.
func Literal(want any) Validator {
	return func(v any) (any, error) {
		if pyval.Equal(v, want) {
			return v, nil
		}
		return nil, Errorf("not a valid value")
	}
}

// AnyLiteral is probatio.Any over constant values: a value equal to one
// of them, else "expected <a> or <b>".
func AnyLiteral(values ...any) Validator {
	reprs := make([]string, len(values))
	for i, x := range values {
		reprs[i] = pyval.Repr(x)
	}
	msg := "expected " + strings.Join(reprs, " or ")
	return func(v any) (any, error) {
		for _, x := range values {
			if pyval.Equal(v, x) {
				return v, nil
			}
		}
		return nil, Errorf(msg)
	}
}

// Msg replaces the message of any error from f (a validator's msg=).
func Msg(f Validator, msg string) Validator {
	return func(v any) (any, error) {
		out, err := f(v)
		if err != nil {
			iv := asInvalid(err)
			return nil, &Invalid{
				Msg:            msg,
				Path:           iv.Path,
				Candidates:     iv.Candidates,
				Code:           iv.Code,
				TranslationKey: iv.TranslationKey,
				Placeholders:   iv.Placeholders,
			}
		}
		return out, nil
	}
}

// Type checks.

// Bool is the bool type (isinstance).
func Bool(v any) (any, error) {
	if _, ok := v.(bool); ok {
		return v, nil
	}
	return nil, Errorf("expected bool")
}

// Str is the str type.
func Str(v any) (any, error) {
	if _, ok := v.(string); ok {
		return v, nil
	}
	return nil, Errorf("expected str")
}

// Int is the int type (bool is an int, as in Python).
func Int(v any) (any, error) {
	switch v.(type) {
	case int64, bool:
		return v, nil
	}
	return nil, Errorf("expected int")
}

// Float is the float type as a top-level schema: an int (not a bool) is
// accepted and converted.
func Float(v any) (any, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case int64:
		return float64(x), nil
	}
	return nil, Errorf("expected float")
}

// Mapping is the dict type.
func Mapping(v any) (any, error) {
	if _, ok := v.(*pyval.Dict); ok {
		return v, nil
	}
	return nil, Errorf("expected dict")
}

// Coercions (probatio.Coerce).

// CoerceFloat is Coerce(float).
func CoerceFloat(v any) (any, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1.0, nil
		}
		return 0.0, nil
	case int64:
		return float64(x), nil
	case float64:
		return x, nil
	case string:
		if f, err := pyval.ParseFloat(x); err == nil {
			return f, nil
		}
	}
	return nil, Errorf("expected float")
}

// pyInt implements int(v) for the value kinds schemas see.
func pyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int64:
		return x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) >= 9.2e18 {
			return 0, false
		}
		return int64(x), true
	case string:
		return parseInt(x)
	}
	return 0, false
}

// parseInt parses a Python int literal in base 10 (int(str)).
func parseInt(s string) (int64, bool) {
	t := strings.TrimFunc(s, unicode.IsSpace)
	body := strings.TrimLeft(t, "+-")
	if len(t)-len(body) > 1 || body == "" {
		return 0, false
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '_' {
			if i == 0 || i == len(body)-1 || body[i-1] == '_' {
				return 0, false
			}
			continue
		}
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(t[:len(t)-len(body)]+strings.ReplaceAll(body, "_", ""), 10, 64)
	return n, err == nil
}

// CoerceInt is Coerce(int).
func CoerceInt(v any) (any, error) {
	if n, ok := pyInt(v); ok {
		return n, nil
	}
	return nil, Errorf("expected int")
}

// CoerceStr is Coerce(str).
func CoerceStr(v any) (any, error) { return pyval.Str(v), nil }

// CoerceTuple is Coerce(tuple).
func CoerceTuple(v any) (any, error) {
	switch x := v.(type) {
	case pyval.Tuple:
		return x, nil
	case *pyval.List:
		return pyval.Tuple(append([]any{}, x.Items...)), nil
	case []any:
		return pyval.Tuple(append([]any{}, x...)), nil
	case string:
		out := pyval.Tuple{}
		for _, r := range x {
			out = append(out, string(r))
		}
		return out, nil
	case *pyval.Dict:
		out := pyval.Tuple{}
		for i := range x.Len() {
			k, _ := x.At(i)
			out = append(out, k)
		}
		return out, nil
	}
	return nil, Errorf("expected tuple")
}

// CoerceEnum is Coerce(<StrEnum>): the value must equal one of the enum
// values; name is the enum class name used in the message.
//
// shortcut: the result is the plain value; CoerceStrEnum gives the member,
// whose repr shows in error messages, for the schemas that need it.
func CoerceEnum(name string, values ...string) Validator {
	quoted := make([]string, len(values))
	for i, s := range values {
		quoted[i] = pyval.Repr(s)
	}
	msg := fmt.Sprintf("expected %s or one of %s", name, strings.Join(quoted, ", "))
	return func(v any) (any, error) {
		if s, ok := v.(string); ok {
			if slices.Contains(values, s) {
				return s, nil
			}
		}
		return nil, suggest(Errorf(msg), v, values)
	}
}

// CoerceStrEnum is CoerceEnum giving the enum member. names maps the
// values whose member name is not the upper-cased value.
func CoerceStrEnum(class string, names map[string]string, values ...string) Validator {
	coerce := CoerceEnum(class, values...)
	return func(v any) (any, error) {
		if s, ok := pyval.AsStr(v); ok {
			v = s
		}
		out, err := coerce(v)
		if err != nil {
			return nil, err
		}
		s := out.(string)
		name, ok := names[s]
		if !ok {
			name = strings.ToUpper(s)
		}
		return pyval.StrEnum{Class: class, Name: name, Value: s}, nil
	}
}

// Comparisons.

func compare(op string, a, b any) (bool, error) {
	cmp, unordered, err := pyval.Compare(op, a, b)
	if err != nil {
		return false, err
	}
	if unordered {
		return false, nil
	}
	switch op {
	case ">=":
		return cmp >= 0, nil
	case ">":
		return cmp > 0, nil
	case "<=":
		return cmp <= 0, nil
	default:
		return cmp < 0, nil
	}
}

// RangeOpts configures Range; nil bounds are open.
type RangeOpts struct {
	Min, Max                 any
	MinExcluded, MaxExcluded bool
}

// Range requires min <= v <= max (probatio.Range); the value is returned
// unchanged.
func Range(o RangeOpts) Validator {
	return func(v any) (any, error) {
		if o.Min != nil {
			op, msg := ">=", "value must be at least "
			if o.MinExcluded {
				op, msg = ">", "value must be higher than "
			}
			ok, err := compare(op, v, o.Min)
			if err != nil {
				return nil, Errorf("invalid value or type")
			}
			if !ok {
				return nil, Errorf(msg + pyval.Str(o.Min))
			}
		}
		if o.Max != nil {
			op, msg := "<=", "value must be at most "
			if o.MaxExcluded {
				op, msg = "<", "value must be lower than "
			}
			ok, err := compare(op, v, o.Max)
			if err != nil {
				return nil, Errorf("invalid value or type")
			}
			if !ok {
				return nil, Errorf(msg + pyval.Str(o.Max))
			}
		}
		return v, nil
	}
}

// Clamp pins the value into [lo, hi] (nil: open).
func Clamp(lo, hi any) Validator {
	return func(v any) (any, error) {
		if lo != nil {
			lt, err := compare("<", v, lo)
			if err != nil {
				return nil, Errorf("invalid value or type")
			}
			if lt {
				return lo, nil
			}
		}
		if hi != nil {
			gt, err := compare(">", v, hi)
			if err != nil {
				return nil, Errorf("invalid value or type")
			}
			if gt {
				return hi, nil
			}
		}
		return v, nil
	}
}

// Length bounds len(v) (probatio.Length); a negative bound is unset.
func Length(lo, hi int) Validator {
	return func(v any) (any, error) {
		if lo < 0 && hi < 0 {
			return v, nil
		}
		n, err := pyval.Len(v)
		if err != nil {
			return nil, Errorf("value has no length")
		}
		if lo >= 0 && n < lo {
			return nil, Errorf("length of value must be at least " + pyval.Str(int64(lo)))
		}
		if hi >= 0 && n > hi {
			return nil, Errorf("length of value must be at most " + pyval.Str(int64(hi)))
		}
		return v, nil
	}
}

// Percentage requires a number (or "NN%") in 0..100, returning the value.
func Percentage(v any) (any, error) {
	bad := Errorf("expected a percentage between 0 and 100")
	if _, ok := v.(bool); ok {
		return nil, bad
	}
	raw := v
	if s, ok := v.(string); ok {
		raw = strings.TrimSuffix(s, "%")
	}
	f, err := pyval.PyFloat(raw)
	if err != nil || !(f >= 0 && f <= 100) {
		return nil, bad
	}
	return v, nil
}

// In requires membership (probatio.In); the message lists the members
// sorted and suggests close string members.
func In(members ...any) Validator {
	sorted := sortedForMessage(members)
	msg := "value must be one of " + listed(sorted)
	var pool []string
	reprs := map[string]string{}
	for _, m := range members {
		switch m := m.(type) {
		case string:
			pool = append(pool, m)
			reprs[m] = pyval.Repr(m)
		case pyval.StrEnum:
			pool = append(pool, m.Value)
			reprs[m.Value] = pyval.Repr(m)
		}
	}
	return func(v any) (any, error) {
		for _, m := range members {
			if pyval.Equal(v, m) {
				return v, nil
			}
		}
		return nil, suggestAs(&Invalid{
			Msg:            msg,
			Code:           "not_in_list",
			TranslationKey: "value_one_of",
			Placeholders:   map[string]any{"values": sorted},
		}, v, pool, func(s string) string { return reprs[s] })
	}
}

// NotIn requires absence (probatio.NotIn).
func NotIn(members ...any) Validator {
	sorted := sortedForMessage(members)
	msg := "value must not be one of " + listed(sorted)
	return func(v any) (any, error) {
		for _, m := range members {
			if pyval.Equal(v, m) {
				return nil, &Invalid{
					Msg:            msg,
					Code:           "in_list",
					TranslationKey: "value_not_one_of",
					Placeholders:   map[string]any{"values": sorted},
				}
			}
		}
		return v, nil
	}
}

// maxListed is probatio's _MAX_LISTED_VALUES: longer lists are cut in
// messages.
const maxListed = 40

// listed renders a message's list placeholder (probatio's _display).
func listed(xs []any) string {
	if len(xs) <= maxListed {
		return pyval.Repr(pyval.NewList(xs...))
	}
	parts := make([]string, maxListed)
	for i, x := range xs[:maxListed] {
		parts[i] = pyval.Repr(x)
	}
	return "[" + strings.Join(parts, ", ") + ", ...] (" + pyval.Str(int64(len(xs)-maxListed)) + " more not shown)"
}

// InStr is In over strings.
func InStr(members ...string) Validator {
	ms := make([]any, len(members))
	for i, s := range members {
		ms[i] = s
	}
	return In(ms...)
}

// sortedForMessage is probatio's _sorted_for_message: the members sorted,
// or as given when they do not compare.
func sortedForMessage(members []any) []any {
	sorted := append([]any{}, members...)
	for i := 1; i < len(sorted); i++ {
		if _, err := pyval.Less(sorted[i-1], sorted[i]); err != nil {
			return append([]any{}, members...)
		}
	}
	insertionSort(sorted)
	return sorted
}

func insertionSort(xs []any) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0; j-- {
			if less, _ := pyval.Less(xs[j], xs[j-1]); !less {
				break
			}
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}

// Lower is str(v).lower().
func Lower(v any) (any, error) { return strings.ToLower(pyval.Str(v)), nil }

// Upper is str(v).upper().
func Upper(v any) (any, error) { return strings.ToUpper(pyval.Str(v)), nil }

// Sequences.

func items(v any) ([]any, bool) {
	switch x := v.(type) {
	case *pyval.List:
		return x.Items, true
	case pyval.Tuple:
		return x, true
	case []any:
		return x, true
	}
	return nil, false
}

// EnsureList wraps a non-list in a list; None becomes [].
func EnsureList(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return pyval.NewList(), nil
	case *pyval.List:
		return x, nil
	}
	return pyval.NewList(v), nil
}

// RemoveFalsy is cv.remove_falsy: the list without its falsy items.
func RemoveFalsy(v any) (any, error) {
	out := pyval.NewList()
	for _, x := range v.(*pyval.List).Items {
		if pyval.Truthy(x) {
			out.Items = append(out.Items, x)
		}
	}
	return out, nil
}

// NonEmpty requires len(v) > 0.
func NonEmpty(v any) (any, error) {
	n, err := pyval.Len(v)
	if err != nil || n == 0 {
		return nil, Errorf("value must not be empty")
	}
	return v, nil
}

// ListOf validates a list whose items match any of the validators
// (a [validator] schema).
func ListOf(vs ...Validator) Validator {
	item := vs[0]
	if len(vs) > 1 {
		item = Any(vs...)
	}
	return func(v any) (any, error) {
		l, ok := v.(*pyval.List)
		if !ok {
			return nil, Errorf("expected a list")
		}
		out := make([]any, len(l.Items))
		var errs []*Invalid
		for i, it := range l.Items {
			nv, err := item(it)
			if err != nil {
				errs = append(errs, prepend(err, i).leaves()...)
				continue
			}
			out[i] = nv
		}
		if errs != nil {
			return nil, multiple(errs)
		}
		return pyval.NewList(out...), nil
	}
}

// StrMap is the {str: str} schema: a dict whose values are all str.
func StrMap(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, Errorf("expected a mapping")
	}
	var errs []*Invalid
	for i := range d.Len() {
		k, x := d.At(i)
		if _, ok := x.(string); !ok {
			errs = append(errs, prepend(Errorf("expected str"), k))
		}
	}
	if errs != nil {
		return nil, multiple(errs)
	}
	return d, nil
}

// StrKeyed is the {str: value} schema: str keys, each value validated.
func StrKeyed(value Validator) Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, Errorf("expected a dictionary")
		}
		out := pyval.NewDict()
		var errs []*Invalid
		for i := range d.Len() {
			k, x := d.At(i)
			if _, ok := k.(string); !ok {
				errs = append(errs, prepend(Errorf("extra keys not allowed"), k))
				continue
			}
			nx, err := value(x)
			if err != nil {
				errs = append(errs, prepend(err, k).leaves()...)
				continue
			}
			_ = out.Set(k, nx)
		}
		if errs != nil {
			return nil, multiple(errs)
		}
		return out, nil
	}
}

// SlugKeys is cv.schema_with_slug_keys: a dict whose keys are slugs,
// validated as {str: value}.
func SlugKeys(value Validator) Validator { return SlugKeysBy(Slug, value) }

// SlugKeysBy is cv.schema_with_slug_keys with its slug_validator.
func SlugKeysBy(slug, value Validator) Validator {
	keyed := StrKeyed(value)
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, Errorf("expected dictionary")
		}
		for i := range d.Len() {
			k, _ := d.At(i)
			if _, err := slug(k); err != nil {
				return nil, err
			}
		}
		return keyed(d)
	}
}

// CodeKey marks an error a key validator raised: config.py reports it
// without "for dictionary value".
const CodeKey = "key_invalid"

// KeyedBy is the {key: value} schema with validator keys
// (probatio.Schema({cv.entity_id: ...})): every key and value is
// validated; a key validated to one already seen replaces its value.
func KeyedBy(key, value Validator) Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, Errorf("expected a mapping")
		}
		out := pyval.NewDict()
		var errs []*Invalid
		for i := range d.Len() {
			k, x := d.At(i)
			nk, err := key(k)
			if err != nil {
				e := prepend(err, k)
				e.Code = CodeKey
				errs = append(errs, e)
				continue
			}
			nx, err := value(x)
			if err != nil {
				errs = append(errs, prepend(err, k).leaves()...)
				continue
			}
			_ = out.Set(nk, nx)
		}
		if errs != nil {
			return nil, multiple(errs)
		}
		return out, nil
	}
}

// Path is cv.path: a string without "~" or "..".
func Path(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, Errorf("Expected a string")
	}
	if strings.Contains(s, "~") || strings.Contains(s, "..") {
		return nil, Errorf("Invalid path")
	}
	return s, nil
}

// IsDir is probatio.IsDir: the path of an existing directory.
func IsDir(v any) (any, error) {
	if pyval.Truthy(v) {
		if st, err := os.Stat(pyval.Str(v)); err == nil && st.IsDir() {
			return v, nil
		}
	}
	return nil, Errorf("not a directory")
}

// IsFile is cv.isfile: the path, with "~" expanded, of a readable file.
func IsFile(v any) (any, error) {
	if v == nil {
		return nil, Errorf("None is not file")
	}
	p := pyval.Str(v)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = home + p[1:]
		}
	}
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return nil, Errorf("not a file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, Errorf("file not readable")
	}
	_ = f.Close()
	return p, nil
}

// Port is probatio.Port: a TCP/UDP port number as an int.
func Port(v any) (any, error) {
	bad := Errorf("expected a port number between 1 and 65535")
	switch x := v.(type) {
	case bool:
		return nil, bad
	case float64:
		if x != math.Trunc(x) {
			return nil, bad
		}
	}
	n, err := CoerceInt(v)
	if err != nil {
		return nil, bad
	}
	if p, ok := n.(int64); !ok || p < 1 || p > 65535 {
		return nil, bad
	}
	return n, nil
}

// ExactSequence validates a list or tuple position by position, keeping
// its type.
func ExactSequence(vs ...Validator) Validator {
	return func(v any) (any, error) {
		xs, ok := items(v)
		if !ok || len(xs) != len(vs) {
			return nil, Errorf(fmt.Sprintf("expected a sequence of %d items", len(vs)))
		}
		out := make([]any, len(xs))
		var errs []*Invalid
		for i, f := range vs {
			nv, err := f(xs[i])
			if err != nil {
				errs = append(errs, prepend(err, i).leaves()...)
				continue
			}
			out[i] = nv
		}
		if errs != nil {
			return nil, multiple(errs)
		}
		switch v.(type) {
		case pyval.Tuple:
			return pyval.Tuple(out), nil
		case *pyval.List:
			return pyval.NewList(out...), nil
		}
		return out, nil
	}
}

// Unique is probatio.Unique() over a list of hashable values.
//
// shortcut: with several duplicates the message lists them in first
// duplicate order (HA: set order).
func Unique(v any) (any, error) {
	l, ok := v.(*pyval.List)
	if !ok {
		return v, nil
	}
	var seen, dups []any
	for _, x := range l.Items {
		if slices.ContainsFunc(seen, func(y any) bool { return pyval.Equal(x, y) }) {
			if !slices.ContainsFunc(dups, func(y any) bool { return pyval.Equal(x, y) }) {
				dups = append(dups, x)
			}
			continue
		}
		seen = append(seen, x)
	}
	if dups != nil {
		return nil, Errorf("contains duplicate items: " + pyval.Repr(pyval.NewList(dups...)))
	}
	return v, nil
}
