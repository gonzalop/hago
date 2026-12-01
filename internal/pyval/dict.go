package pyval

import (
	"maps"
	"math"
	"math/big"
	"strconv"
	"strings"
)

type (
	noneKey  struct{}
	bigKey   string
	tupleKey string
	nanKey   struct{ p *float64 }
)

// Key returns a comparable Go value that is equal for two Python values
// exactly when they are equal as dict keys (so 1, 1.0 and True collide).
func Key(v any) (any, error) {
	switch v := v.(type) {
	case nil:
		return noneKey{}, nil
	case bool:
		if v {
			return int64(1), nil
		}
		return int64(0), nil
	case int64:
		return v, nil
	case *big.Int:
		return bigKey(v.String()), nil
	case float64:
		if math.IsNaN(v) {
			return nanKey{&v}, nil
		}
		if v == math.Trunc(v) && !math.IsInf(v, 0) {
			if v >= -9.223372036854775808e18 && v < 9.223372036854775808e18 {
				return int64(v), nil
			}
			b, _ := new(big.Float).SetFloat64(v).Int(nil)
			return bigKey(b.String()), nil
		}
		return v, nil
	case string:
		return v, nil
	case Tuple:
		var b strings.Builder
		for _, item := range v {
			k, err := Key(item)
			if err != nil {
				return nil, err
			}
			writeKey(&b, k)
		}
		return tupleKey(b.String()), nil
	case Bytes:
		return bytesKey(v), nil
	case Hasher:
		return v.PyHash()
	case *List, *Dict, *Set:
		return nil, TypeError("unhashable type: '%s'", QualName(v))
	}
	// Opaque host values hash by identity when they are comparable.
	return v, nil
}

func writeKey(b *strings.Builder, k any) {
	var buf [24]byte
	switch k := k.(type) {
	case noneKey:
		b.WriteString("N;")
	case int64:
		b.WriteString("i")
		b.Write(strconv.AppendInt(buf[:0], k, 10))
		b.WriteByte(';')
	case bigKey:
		b.WriteString("i")
		b.WriteString(string(k))
		b.WriteByte(';')
	case float64:
		b.WriteString("f")
		b.WriteString(reprFloat(k))
		b.WriteByte(';')
	case string:
		b.WriteString("s")
		b.Write(strconv.AppendInt(buf[:0], int64(len(k)), 10))
		b.WriteByte(':')
		b.WriteString(k)
	case bytesKey:
		b.WriteString("b")
		b.Write(strconv.AppendInt(buf[:0], int64(len(k)), 10))
		b.WriteByte(':')
		b.WriteString(string(k))
	case tupleKey:
		b.WriteString("(")
		b.WriteString(string(k))
		b.WriteString(")")
	default:
		b.WriteString("o")
		b.WriteString(Repr(k))
		b.WriteByte(';')
	}
}

// bytesKey is the key of a bytes value.
type bytesKey string

// Dict is a Python dict: a hash map that preserves insertion order.
type Dict struct {
	keys []any
	vals []any
	idx  map[any]int
}

// NewDict returns an empty dict.
func NewDict() *Dict { return &Dict{idx: map[any]int{}} }

// DictOf builds a dict from alternating string keys and values.
func DictOf(kv ...any) *Dict {
	d := NewDict()
	for i := 0; i+1 < len(kv); i += 2 {
		_ = d.Set(kv[i], kv[i+1])
	}
	return d
}

// Len returns the number of entries.
func (d *Dict) Len() int { return len(d.keys) }

// OrNone returns nil if d is nil, or d as any otherwise (avoiding a typed nil
// interface value).
func (d *Dict) OrNone() any {
	if d == nil {
		return nil
	}
	return d
}

// Get returns the value stored under key.
func (d *Dict) Get(key any) (v any, ok bool) {
	k, err := Key(key)
	if err != nil {
		return nil, false
	}
	i, ok := d.idx[k]
	if !ok {
		return nil, false
	}
	return d.vals[i], true
}

// GetStr is Get for a string key.
func (d *Dict) GetStr(key string) (v any, ok bool) {
	i, ok := d.idx[key]
	if !ok {
		return nil, false
	}
	return d.vals[i], true
}

// Value returns the value stored under a string key, or nil if d is nil or the
// key is absent.
func (d *Dict) Value(key string) any {
	if d == nil {
		return nil
	}
	v, _ := d.GetStr(key)
	return v
}

// HasStr reports whether d is non-nil and contains string key.
func (d *Dict) HasStr(key string) bool {
	if d == nil {
		return false
	}
	_, ok := d.GetStr(key)
	return ok
}

// StrOK returns the string value stored under key and whether it was present
// and of type string. Safe on a nil Dict.
func (d *Dict) StrOK(key string) (string, bool) {
	if d == nil {
		return "", false
	}
	v, ok := d.GetStr(key)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// Str returns the string value stored under key, or "" if d is nil, the key is
// absent, or the value is not a string.
func (d *Dict) Str(key string) string {
	s, _ := d.StrOK(key)
	return s
}

// DictOK returns the *Dict value stored under key and whether it was present
// and of type *Dict. Safe on a nil Dict.
func (d *Dict) DictOK(key string) (*Dict, bool) {
	if d == nil {
		return nil, false
	}
	v, ok := d.GetStr(key)
	if !ok {
		return nil, false
	}
	sub, ok := v.(*Dict)
	return sub, ok
}

// BoolOr returns the bool value stored under key, or def if d is nil, the key
// is absent, or the value is not a bool.
func (d *Dict) BoolOr(key string, def bool) bool {
	if d == nil {
		return def
	}
	if v, ok := d.GetStr(key); ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

// Set stores value under key; it fails for unhashable keys.
func (d *Dict) Set(key, value any) error {
	k, err := Key(key)
	if err != nil {
		return err
	}
	if i, ok := d.idx[k]; ok {
		d.vals[i] = value
		return nil
	}
	d.idx[k] = len(d.keys)
	d.keys = append(d.keys, key)
	d.vals = append(d.vals, value)
	return nil
}

// Delete removes key and reports whether it was present.
func (d *Dict) Delete(key any) bool {
	k, err := Key(key)
	if err != nil {
		return false
	}
	i, ok := d.idx[k]
	if !ok {
		return false
	}
	delete(d.idx, k)
	d.keys = append(d.keys[:i], d.keys[i+1:]...)
	d.vals = append(d.vals[:i], d.vals[i+1:]...)
	for j := i; j < len(d.keys); j++ {
		kj, _ := Key(d.keys[j])
		d.idx[kj] = j
	}
	return true
}

// Keys returns the keys in insertion order. The slice must not be modified.
func (d *Dict) Keys() []any { return d.keys }

// Values returns the values in insertion order. The slice must not be modified.
func (d *Dict) Values() []any { return d.vals }

// At returns the i-th entry in insertion order.
func (d *Dict) At(i int) (key, value any) { return d.keys[i], d.vals[i] }

// Copy returns a shallow copy.
func (d *Dict) Copy() *Dict {
	c := &Dict{
		keys: append([]any(nil), d.keys...),
		vals: append([]any(nil), d.vals...),
		idx:  make(map[any]int, len(d.idx)),
	}
	maps.Copy(c.idx, d.idx)
	return c
}

// Set is a Python set. Iteration follows insertion order, which Python does
// not guarantee; callers needing Python's order for small ints and strings
// must not rely on it.
type Set struct {
	d Dict
}

// NewSet returns a set of the given items; unhashable items are an error.
func NewSet(items ...any) (*Set, error) {
	s := &Set{d: Dict{idx: map[any]int{}}}
	for _, item := range items {
		if err := s.Add(item); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Add inserts item.
func (s *Set) Add(item any) error { return s.d.Set(item, nil) }

// Has reports membership.
func (s *Set) Has(item any) bool {
	_, ok := s.d.Get(item)
	return ok
}

// Len returns the number of items.
func (s *Set) Len() int { return s.d.Len() }

// Items returns the items. The slice must not be modified.
func (s *Set) Items() []any { return s.d.keys }
