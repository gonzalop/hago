package registry

import (
	"fmt"
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// Opt is an optional argument: HA's "value | UNDEFINED". The zero value is
// unset. Nullable values use a pointer type (Opt[*string]), where Set(nil)
// is Python's None.
type Opt[T any] struct {
	v   T
	set bool
}

// Set returns an Opt holding v.
func Set[T any](v T) Opt[T] { return Opt[T]{v: v, set: true} }

// Str returns a set Opt[*string] holding s.
func Str(s string) Opt[*string] { return Set(&s) }

// Null returns a set Opt[*string] holding None.
func Null() Opt[*string] { return Set[*string](nil) }

// Get returns the value and whether it is set.
func (o Opt[T]) Get() (T, bool) { return o.v, o.set }

// IsSet reports whether the option is set.
func (o Opt[T]) IsSet() bool { return o.set }

// Ptr returns a pointer to s.
//
//go:fix inline
func Ptr[T any](v T) *T { return new(v) }

// strEq compares nullable strings.
func strEq(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func nullable(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func strList(items []string) *pyval.List {
	l := &pyval.List{Items: make([]any, len(items))}
	for i, s := range items {
		l.Items[i] = s
	}
	return l
}

// sameSet reports whether a and b hold the same strings, ignoring order
// (Python set equality).
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, s := range a {
		if !slices.Contains(b, s) {
			return false
		}
	}
	return true
}

// uniq returns items without duplicates, keeping the first occurrence.
func uniq(items []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func without(items []string, s string) []string {
	return slices.DeleteFunc(slices.Clone(items), func(x string) bool { return x == s })
}

func isoTime(t time.Time) string { return pyval.IsoFormat(t) }

// parseTime parses datetime.fromisoformat output as stored by HA.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse("2006-01-02T15:04:05.999999-07:00", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid isoformat string: %q", s)
	}
	if _, off := t.Zone(); off == 0 {
		t = t.UTC()
	}
	return t, nil
}

// fields reads a stored JSON object, collecting the first error.
type fields struct {
	d   *pyval.Dict
	err error
}

func newFields(v any) (*fields, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, fmt.Errorf("expected a JSON object, got %s", pyval.TypeName(v))
	}
	return &fields{d: d}, nil
}

func (f *fields) fail(key, want string, v any) {
	if f.err == nil {
		f.err = fmt.Errorf("%s: expected %s, got %s", key, want, pyval.Repr(v))
	}
}

func (f *fields) raw(key string) (any, bool) {
	v, ok := f.d.GetStr(key)
	if !ok && f.err == nil {
		f.err = fmt.Errorf("missing key %q", key)
	}
	return v, ok
}

func (f *fields) has(key string) bool {
	_, ok := f.d.GetStr(key)
	return ok
}

func (f *fields) str(key string) string {
	v, ok := f.raw(key)
	if !ok {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		f.fail(key, "string", v)
	}
	return s
}

func (f *fields) nstr(key string) *string {
	v, ok := f.raw(key)
	if !ok || v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		f.fail(key, "string or null", v)
		return nil
	}
	return &s
}

// optNstr is nstr for keys older stores may lack (dict.get).
func (f *fields) optNstr(key string) *string {
	if !f.has(key) {
		return nil
	}
	return f.nstr(key)
}

func (f *fields) boolean(key string) bool {
	v, ok := f.raw(key)
	if !ok {
		return false
	}
	b, ok := v.(bool)
	if !ok {
		f.fail(key, "bool", v)
	}
	return b
}

func (f *fields) integer(key string) int64 {
	v, ok := f.raw(key)
	if !ok {
		return 0
	}
	i, ok := v.(int64)
	if !ok {
		f.fail(key, "int", v)
	}
	return i
}

func (f *fields) nint(key string) *int64 {
	v, ok := f.raw(key)
	if !ok || v == nil {
		return nil
	}
	i, ok := v.(int64)
	if !ok {
		f.fail(key, "int or null", v)
		return nil
	}
	return &i
}

func (f *fields) list(key string) []any {
	v, ok := f.raw(key)
	if !ok {
		return nil
	}
	l, ok := v.(*pyval.List)
	if !ok {
		f.fail(key, "list", v)
		return nil
	}
	return l.Items
}

func (f *fields) strs(key string) []string {
	items := f.list(key)
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			f.fail(key, "list of strings", it)
			continue
		}
		out = append(out, s)
	}
	return out
}

// strSet is strs with Python set() semantics (duplicates dropped).
func (f *fields) strSet(key string) []string { return uniq(f.strs(key)) }

func (f *fields) nstrs(key string) []*string {
	items := f.list(key)
	out := make([]*string, 0, len(items))
	for _, it := range items {
		switch s := it.(type) {
		case nil:
			out = append(out, nil)
		case string:
			out = append(out, &s)
		default:
			f.fail(key, "list of strings or nulls", it)
		}
	}
	return out
}

func (f *fields) pairs(key string) [][2]string {
	items := f.list(key)
	out := make([][2]string, 0, len(items))
	for _, it := range items {
		l, ok := it.(*pyval.List)
		if !ok || len(l.Items) != 2 {
			f.fail(key, "list of pairs", it)
			continue
		}
		a, aok := l.Items[0].(string)
		b, bok := l.Items[1].(string)
		if !aok || !bok {
			f.fail(key, "list of string pairs", it)
			continue
		}
		p := [2]string{a, b}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func (f *fields) dict(key string) *pyval.Dict {
	v, ok := f.raw(key)
	if !ok {
		return pyval.NewDict()
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		f.fail(key, "object", v)
		return pyval.NewDict()
	}
	return d
}

func (f *fields) ndict(key string) *pyval.Dict {
	v, ok := f.raw(key)
	if !ok || v == nil {
		return nil
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		f.fail(key, "object or null", v)
	}
	return d
}

func (f *fields) time(key string) time.Time {
	s := f.str(key)
	if f.err != nil {
		return time.Time{}
	}
	t, err := parseTime(s)
	if err != nil && f.err == nil {
		f.err = fmt.Errorf("%s: %w", key, err)
	}
	return t
}

func (f *fields) ntime(key string) *time.Time {
	s := f.nstr(key)
	if s == nil || *s == "" {
		return nil
	}
	t, err := parseTime(*s)
	if err != nil && f.err == nil {
		f.err = fmt.Errorf("%s: %w", key, err)
	}
	return &t
}

func pairList(items [][2]string) *pyval.List {
	l := &pyval.List{Items: make([]any, len(items))}
	for i, p := range items {
		l.Items[i] = pyval.NewList(p[0], p[1])
	}
	return l
}

// pairUnion returns a | b keeping a's order.
func pairUnion(a, b [][2]string) [][2]string {
	out := slices.Clone(a)
	for _, p := range b {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func pairSubset(a, b [][2]string) bool {
	for _, p := range a {
		if !slices.Contains(b, p) {
			return false
		}
	}
	return true
}

// dictCopy deep-copies JSON-like values so stored entries never alias
// caller-owned dicts.
func dictCopy(d *pyval.Dict) *pyval.Dict {
	if d == nil {
		return nil
	}
	v, _ := deepCopy(d).(*pyval.Dict)
	return v
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, deepCopy(val))
		}
		return out
	case *pyval.List:
		out := &pyval.List{Items: make([]any, len(x.Items))}
		for i, it := range x.Items {
			out.Items[i] = deepCopy(it)
		}
		return out
	}
	return v
}

// jsonEqual compares JSON-like values (Python ==; dict order ignored).
func jsonEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return pyval.Equal(a, b)
}

// rawJSON encodes a storage fragment (cached_json_fragment).
func rawJSON(d *pyval.Dict) pyval.RawJSON {
	b, err := pyval.Orjson(d)
	if err != nil {
		// Entries hold only JSON values; this cannot happen for data that
		// was decoded from JSON or built by the registry.
		panic(err)
	}
	return pyval.RawJSON(b)
}
