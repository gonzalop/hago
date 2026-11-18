package auth

import (
	"crypto/subtle"
	"fmt"
	"math"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// fields reads stored JSON objects; the first error sticks (HA raises
// KeyError/TypeError and fails the load).
type fields struct {
	d   *pyval.Dict
	err error
}

func asDict(v any) *pyval.Dict {
	d, _ := v.(*pyval.Dict)
	return d
}

func (f *fields) fail(format string, args ...any) {
	if f.err == nil {
		f.err = fmt.Errorf(format, args...)
	}
}

func (f *fields) get(key string) (any, bool) {
	if f.d == nil {
		f.fail("expected an object")
		return nil, false
	}
	v, ok := f.d.GetStr(key)
	if !ok {
		f.fail("missing key %q", key)
	}
	return v, ok
}

func (f *fields) str(key string) string {
	v, ok := f.get(key)
	if !ok {
		return ""
	}
	s, isStr := v.(string)
	if !isStr {
		f.fail("%q: expected a string", key)
	}
	return s
}

// nstr reads a required key that may be null.
func (f *fields) nstr(key string) *string {
	v, ok := f.get(key)
	if !ok || v == nil {
		return nil
	}
	s, isStr := v.(string)
	if !isStr {
		f.fail("%q: expected a string or null", key)
		return nil
	}
	return &s
}

// optNstr reads an optional key (dict.get).
func (f *fields) optNstr(key string) *string {
	if f.d == nil {
		return nil
	}
	v, _ := f.d.GetStr(key)
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func (f *fields) bool(key string) bool {
	v, ok := f.get(key)
	if !ok {
		return false
	}
	return pyval.Truthy(v)
}

func (f *fields) dict(key string) *pyval.Dict {
	v, ok := f.get(key)
	if !ok {
		return nil
	}
	d, isDict := v.(*pyval.Dict)
	if !isDict {
		f.fail("%q: expected an object", key)
	}
	return d
}

func (f *fields) list(key string) []any {
	v, ok := f.get(key)
	if !ok {
		return nil
	}
	l, isList := v.(*pyval.List)
	if !isList {
		f.fail("%q: expected a list", key)
		return nil
	}
	return l.Items
}

// optList is data.get(key, []).
func (f *fields) optList(key string) []any {
	if f.d == nil {
		return nil
	}
	if l, ok := f.d.GetStr(key); ok {
		if ll, ok := l.(*pyval.List); ok {
			return ll.Items
		}
	}
	return nil
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func (f *fields) optFloat(key string) *float64 {
	if f.d == nil {
		return nil
	}
	v, _ := f.d.GetStr(key)
	if n, ok := number(v); ok {
		return &n
	}
	return nil
}

// seconds is timedelta(seconds=x), rounded to microseconds.
func (f *fields) seconds(key string) time.Duration {
	v, ok := f.get(key)
	if !ok {
		return 0
	}
	n, isNum := number(v)
	if !isNum {
		f.fail("%q: expected a number", key)
	}
	return time.Duration(math.RoundToEven(n*1e6)) * time.Microsecond
}

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
