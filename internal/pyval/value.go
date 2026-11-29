// Package pyval implements the subset of Python's value semantics that Home
// Assistant templates and configuration rely on: truthiness, equality,
// ordering, arithmetic, repr/str formatting and the common methods of the
// built-in types.
//
// Values are plain Go values held in an any:
//
//	None      nil
//	bool      bool
//	int       int64, or *big.Int when it does not fit
//	float     float64
//	str       string (UTF-8; indexed by code point)
//	list      *List
//	tuple     Tuple
//	dict      *Dict
//	set       *Set
//
// Other types take part by implementing the optional interfaces in this
// package (Typer, Truther, Equaler, Orderer, Hasher, Stringer, Reprer,
// Attrer, Itemer, Lener, Iterable, Callable, Container).
package pyval

import (
	"fmt"
	"math"
	"math/big"
)

// List is a Python list.
type List struct {
	Items []any
}

// NewList returns a list holding items.
func NewList(items ...any) *List { return &List{Items: items} }

// StrList returns a *List containing items as strings.
func StrList(items []string) *List {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return &List{Items: out}
}

// OptStrList returns nil if items is nil, or StrList(items) otherwise.
func OptStrList(items []string) any {
	if items == nil {
		return nil
	}
	return StrList(items)
}

// Strings extracts string elements from a *List, returning nil if v is not a
// non-nil *List. Non-string elements are skipped.
func Strings(v any) []string {
	l, _ := v.(*List)
	if l == nil {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, x := range l.Items {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Ptr returns nil if p is nil, or *p otherwise.
func Ptr[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// PtrEqual reports whether a and b are both nil or point to equal values.
func PtrEqual[T comparable](a, b *T) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

// Deref returns *p if p is non-nil, or def otherwise.
func Deref[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

// Min is Python's min(a, b): returns b only when b < a (NaN-preserving).
func Min(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

// Max is Python's max(a, b): returns b only when b > a (NaN-preserving).
func Max(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// Sum is Python 3.12+'s sum() of floats (Neumaier compensated summation).
func Sum(xs []float64) float64 {
	var sum, c float64
	for _, x := range xs {
		t := sum + x
		if math.Abs(sum) >= math.Abs(x) {
			c += (sum - t) + x
		} else {
			c += (x - t) + sum
		}
		sum = t
	}
	if c != 0 && !math.IsInf(c, 0) && !math.IsNaN(c) {
		sum += c
	}
	return sum
}

// Mod is Python's float % (the result takes the sign of b).
func Mod(a, b float64) float64 {
	m := math.Mod(a, b)
	if m != 0 {
		if (b < 0) != (m < 0) {
			m += b
		}
	} else {
		m = math.Copysign(0, b)
	}
	return m
}

// Tuple is a Python tuple.
type Tuple []any

// Error is a Python exception: Kind is the exception class name.
type Error struct {
	Kind string
	Msg  string
}

func (e *Error) Error() string { return e.Kind + ": " + e.Msg }

// Errorf creates an Error of the given exception class.
func Errorf(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...)}
}

// TypeError creates a TypeError.
func TypeError(format string, args ...any) *Error {
	return Errorf("TypeError", format, args...)
}

// ValueError creates a ValueError.
func ValueError(format string, args ...any) *Error {
	return Errorf("ValueError", format, args...)
}

// Optional interfaces for host types.
type (
	// Typer reports the Python type name of a value.
	Typer interface{ PyType() string }
	// Truther overrides truthiness.
	Truther interface{ PyTruthy() bool }
	// Equaler overrides equality. ok is false for NotImplemented.
	Equaler interface{ PyEqual(other any) (eq, ok bool) }
	// Orderer provides ordering. ok is false for NotImplemented.
	Orderer interface {
		PyCompare(other any) (cmp int, ok bool)
	}
	// RichOrderer answers one ordering operator ("<", "<=", ">", ">=")
	// with the receiver on the left, for types whose operators are not a
	// total order or can raise. It takes precedence over Orderer.
	RichOrderer interface {
		PyOrder(op string, other any) (bool, error)
	}
	// StrSubclass is a str subclass: its str value (what str methods
	// see) for code that accepts any str.
	StrSubclass interface{ PyStrValue() string }
	// Hasher returns a comparable Go value identifying the value as a dict key.
	Hasher interface{ PyHash() (any, error) }
	// Stringer overrides str().
	Stringer interface{ PyStr() string }
	// Reprer overrides repr().
	Reprer interface{ PyRepr() string }
	// Attrer provides attribute access.
	Attrer interface {
		PyGetAttr(name string) (v any, ok bool)
	}
	// Itemer provides subscription.
	Itemer interface {
		PyGetItem(key any) (any, error)
	}
	// Lener provides len().
	Lener interface{ PyLen() int }
	// Iterable provides iteration. The callback returns false to stop.
	Iterable interface {
		PyIter(yield func(any) bool) error
	}
	// Container provides the "in" operator.
	Container interface {
		PyContains(item any) (bool, error)
	}
	// Callable is a value that can be called.
	Callable interface {
		PyCall(args []any, kwargs []Kwarg) (any, error)
	}
)

// Kwarg is a keyword argument.
type Kwarg struct {
	Name  string
	Value any
}

// Func adapts a Go function to Callable.
type Func struct {
	Name string
	Fn   func(args []any, kwargs []Kwarg) (any, error)
}

// PyCall implements Callable.
func (f *Func) PyCall(args []any, kwargs []Kwarg) (any, error) { return f.Fn(args, kwargs) }

// PyType implements Typer.
func (f *Func) PyType() string { return "function" }

// PyRepr implements Reprer.
func (f *Func) PyRepr() string { return "<function " + f.Name + ">" }

// AsStr is isinstance(v, str): v's str value.
func AsStr(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case StrSubclass:
		return v.PyStrValue(), true
	}
	return "", false
}

// TypeName returns the Python type name of v.
func TypeName(v any) string {
	switch v := v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case int64, *big.Int:
		return "int"
	case float64:
		return "float"
	case string:
		return "str"
	case *List:
		return "list"
	case Tuple:
		return "tuple"
	case *Dict:
		return "dict"
	case *Set:
		return "set"
	case Typer:
		return v.PyType()
	}
	return fmt.Sprintf("%T", v)
}

// QualName is the name Python's error messages give the type of v: its
// tp_name, which for the C types of the datetime module includes the
// module ("datetime.datetime").
func QualName(v any) string {
	switch v := v.(type) {
	case DateTime, Date, Time, TimeDelta:
		return "datetime." + TypeName(v)
	case *TZInfo:
		if v.Kind == TZZoneInfo {
			return "zoneinfo.ZoneInfo"
		}
		return "datetime.timezone"
	}
	return TypeName(v)
}

// Truthy reports Python truthiness of v.
func Truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case int64:
		return v != 0
	case *big.Int:
		return v.Sign() != 0
	case float64:
		return v != 0
	case string:
		return v != ""
	case *List:
		return len(v.Items) > 0
	case Tuple:
		return len(v) > 0
	case *Dict:
		return v.Len() > 0
	case *Set:
		return v.Len() > 0
	case Truther:
		return v.PyTruthy()
	case Lener:
		return v.PyLen() > 0
	}
	return true
}

// IsNumber reports whether v is a bool, int or float.
func IsNumber(v any) bool {
	switch v.(type) {
	case bool, int64, *big.Int, float64:
		return true
	}
	return false
}

// IsInt reports whether v is an int (bools excluded).
func IsInt(v any) bool {
	switch v.(type) {
	case int64, *big.Int:
		return true
	}
	return false
}

// NormInt returns b as an int64 when it fits, or b otherwise.
func NormInt(b *big.Int) any {
	if b.IsInt64() {
		return b.Int64()
	}
	return b
}

func normInt(b *big.Int) any { return NormInt(b) }

// asBig converts a bool or int to a big.Int; ok is false for other types.
func asBig(v any) (*big.Int, bool) {
	switch v := v.(type) {
	case bool:
		if v {
			return big.NewInt(1), true
		}
		return new(big.Int), true
	case int64:
		return big.NewInt(v), true
	case *big.Int:
		return v, true
	}
	return nil, false
}

// asInt64 converts a bool or small int to int64.
func asInt64(v any) (int64, bool) {
	switch v := v.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int64:
		return v, true
	}
	return 0, false
}

// AsFloat converts a bool, int or float to float64.
func AsFloat(v any) (float64, bool) {
	switch v := v.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int64:
		return float64(v), true
	case *big.Int:
		f, _ := new(big.Float).SetInt(v).Float64()
		return f, true
	case float64:
		return v, true
	}
	return 0, false
}

// AsIndex converts an int or bool to a Go int for indexing.
func AsIndex(v any) (int, bool) {
	i, ok := asInt64(v)
	if !ok {
		return 0, false
	}
	return int(i), true
}
