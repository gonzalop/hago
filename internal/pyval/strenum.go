package pyval

import "unicode/utf8"

// StrEnum is a member of a Python StrEnum: a str whose repr is
// <Class.NAME: 'value'>.
type StrEnum struct{ Class, Name, Value string }

// PyType implements Typer.
func (e StrEnum) PyType() string { return e.Class }

// PyStr implements Stringer.
func (e StrEnum) PyStr() string { return e.Value }

// PyRepr implements Reprer.
func (e StrEnum) PyRepr() string { return "<" + e.Class + "." + e.Name + ": " + Repr(e.Value) + ">" }

// PyStrValue implements StrSubclass.
func (e StrEnum) PyStrValue() string { return e.Value }

// PyTruthy implements Truther.
func (e StrEnum) PyTruthy() bool { return e.Value != "" }

// PyLen implements Lener.
func (e StrEnum) PyLen() int { return utf8.RuneCountInString(e.Value) }

// PyJSON implements JSONMarshaler.
func (e StrEnum) PyJSON() any { return e.Value }

// PyHash implements Hasher: it hashes as its value.
func (e StrEnum) PyHash() (any, error) { return e.Value, nil }

// PyEqual implements Equaler: it equals its value.
func (e StrEnum) PyEqual(other any) (bool, bool) {
	s, ok := AsStr(other)
	return ok && s == e.Value, true
}
