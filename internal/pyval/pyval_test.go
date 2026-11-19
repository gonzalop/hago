package pyval

import (
	"math"
	"math/big"
	"testing"
)

func mustBinary(t *testing.T, op string, a, b any) any {
	t.Helper()
	v, err := Binary(op, a, b)
	if err != nil {
		t.Fatalf("%v %s %v: %v", a, op, b, err)
	}
	return v
}

func call(t *testing.T, recv any, name string, args ...any) any {
	t.Helper()
	m, ok := GetAttr(recv, name)
	if !ok {
		t.Fatalf("%s has no attribute %s", TypeName(recv), name)
	}
	v, err := m.(Callable).PyCall(args, nil)
	if err != nil {
		t.Fatalf("%s.%s: %v", TypeName(recv), name, err)
	}
	return v
}

// Expected strings below were produced by CPython 3.14.
func TestRepr(t *testing.T) {
	two70, _ := new(big.Int).SetString("1180591620717411303424", 10)
	tests := []struct {
		v    any
		want string
	}{
		{0.1, "0.1"},
		{1e16, "1e+16"},
		{1e-5, "1e-05"},
		{123456789.0, "123456789.0"},
		{math.Copysign(0, -1), "-0.0"},
		{1.0 / 3, "0.3333333333333333"},
		{"it's", `"it's"`},
		{"a\nb\x00é☃", `'a\nb\x00é☃'`},
		{Tuple{int64(1)}, "(1,)"},
		{DictOf("a", NewList(int64(1), 2.0, nil, true)), "{'a': [1, 2.0, None, True]}"},
		{two70, "1180591620717411303424"},
	}
	for _, tt := range tests {
		if got := Repr(tt.v); got != tt.want {
			t.Errorf("Repr(%#v) = %s, want %s", tt.v, got, tt.want)
		}
	}
}

func TestArithmetic(t *testing.T) {
	tests := []struct {
		op   string
		a, b any
		want string
	}{
		{"//", int64(7), int64(-2), "-4"},
		{"%", int64(-7), int64(3), "2"},
		{"%", 7.5, int64(-2), "-0.5"},
		{"**", int64(2), int64(70), "1180591620717411303424"},
		{"/", int64(7), int64(2), "3.5"},
		{"+", true, int64(1), "2"},
		{"*", "ab", int64(3), "'ababab'"},
		{"+", NewList(int64(1)), NewList(int64(2)), "[1, 2]"},
		{"%", "%05.1f|%-4d|%s|%x|%r", Tuple{3.14159, int64(7), nil, int64(255), "a"}, `"003.1|7   |None|ff|'a'"`},
		{"%", "%(a)s-%(b)03d", DictOf("a", int64(1), "b", int64(2)), "'1-002'"},
	}
	for _, tt := range tests {
		if got := Repr(mustBinary(t, tt.op, tt.a, tt.b)); got != tt.want {
			t.Errorf("%s %s %s = %s, want %s", Repr(tt.a), tt.op, Repr(tt.b), got, tt.want)
		}
	}
	if _, err := Binary("+", "a", int64(1)); err == nil {
		t.Error("str + int should fail")
	}
	if _, err := Binary("//", int64(1), int64(0)); err == nil {
		t.Error("1 // 0 should fail")
	}
}

func TestEqualityAndKeys(t *testing.T) {
	if !Equal(int64(1), 1.0) || !Equal(true, int64(1)) || Equal("1", int64(1)) {
		t.Error("numeric equality")
	}
	d := NewDict()
	_ = d.Set(int64(1), "a")
	_ = d.Set(1.0, "b")
	_ = d.Set(true, "c")
	if d.Len() != 1 || Repr(d) != "{1: 'c'}" {
		t.Errorf("key collisions: %s", Repr(d))
	}
	if err := d.Set(NewList(), 1); err == nil {
		t.Error("list key should be unhashable")
	}
	if c, _, err := Compare("<", Tuple{int64(1), "b"}, Tuple{int64(1), "c"}); err != nil || c >= 0 {
		t.Errorf("tuple compare: %d %v", c, err)
	}
	if _, _, err := Compare("<", "a", int64(1)); err == nil {
		t.Error("str < int should fail")
	}
}

func TestFormatting(t *testing.T) {
	s, err := StrFormat("{:>8.2f}|{:,}|{:08b}|{:^7}|{:e}|{:g}|{:.3}",
		[]any{3.14159, int64(1234567), int64(5), "ab", 12345.678, 0.0000123, 1234.5}, nil)
	if want := "    3.14|1,234,567|00000101|  ab   |1.234568e+04|1.23e-05|1.23e+03"; err != nil || s != want {
		t.Errorf("StrFormat = %q, %v; want %q", s, err, want)
	}
	for _, tt := range []struct {
		v          any
		spec, want string
	}{
		{1234.5, ",.2f", "1,234.50"},
		{0.5, "%", "50.000000%"},
		{1e20, "", "1e+20"},
		{2.0, ".3g", "2"},
		{100.0, "g", "100"},
	} {
		if got, err := Format(tt.v, tt.spec); err != nil || got != tt.want {
			t.Errorf("format(%v, %q) = %q, %v; want %q", tt.v, tt.spec, got, err, tt.want)
		}
	}
}

func TestStrMethods(t *testing.T) {
	tests := []struct {
		got  any
		want string
	}{
		{call(t, "  a  b  ", "split"), "['a', 'b']"},
		{call(t, "a,b,,c", "split", ",", int64(1)), "['a', 'b,,c']"},
		{call(t, "a,b,c", "rsplit", ",", int64(1)), "['a,b', 'c']"},
		{call(t, "hello world", "title"), "'Hello World'"},
		{call(t, "ab", "center", int64(7), "*"), "'***ab**'"},
		{call(t, "abc", "center", int64(6)), "' abc  '"},
		{call(t, "-42", "zfill", int64(6)), "'-00042'"},
		{call(t, "x.y", "startswith", Tuple{"a", "x"}), "True"},
		{call(t, "héllo", "find", "l"), "2"},
	}
	for _, tt := range tests {
		if got := Repr(tt.got); got != tt.want {
			t.Errorf("got %s, want %s", got, tt.want)
		}
	}
	if _, ok := GetAttr(NewList(), "append"); ok {
		t.Error("list.append must not be exposed in the immutable sandbox")
	}
}

func TestSlicing(t *testing.T) {
	l := NewList(int64(0), int64(1), int64(2), int64(3), int64(4))
	for _, tt := range []struct {
		s    SliceSpec
		want string
	}{
		{SliceSpec{int64(1), int64(3), nil}, "[1, 2]"},
		{SliceSpec{nil, nil, int64(-1)}, "[4, 3, 2, 1, 0]"},
		{SliceSpec{nil, int64(-1), int64(2)}, "[0, 2]"},
		{SliceSpec{int64(-2), nil, nil}, "[3, 4]"},
	} {
		v, err := GetItem(l, tt.s)
		if err != nil || Repr(v) != tt.want {
			t.Errorf("slice %+v = %s, %v; want %s", tt.s, Repr(v), err, tt.want)
		}
	}
	if v, _ := GetItem("héllo", int64(-4)); v != "é" {
		t.Errorf("unicode index = %v", v)
	}
}

// Expected outputs produced by orjson 3.x (Home Assistant's json_bytes).
func TestOrjson(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{0.1, "0.1"}, {1.0, "1.0"}, {1e16, "1e+16"}, {1e-5, "0.00001"}, {1.234e-5, "0.00001234"},
		{9.99e-6, "9.99e-6"}, {1e-7, "1e-7"}, {-2.5e-7, "-2.5e-7"}, {1e15, "1000000000000000.0"},
		{math.NaN(), "null"}, {math.Copysign(0, -1), "-0.0"}, {1.7976931348623157e308, "1.7976931348623157e+308"},
		{"é☃\x00 <", "\"é☃\\u0000 <\""},
		{DictOf("b", int64(1), "a", NewList(int64(1), int64(2))), `{"b":1,"a":[1,2]}`},
		{true, "true"}, {nil, "null"},
	}
	for _, c := range cases {
		got, err := Orjson(c.v)
		if err != nil || string(got) != c.want {
			t.Errorf("Orjson(%s) = %s, %v; want %s", Repr(c.v), got, err, c.want)
		}
	}
	d := NewDict()
	_ = d.Set(int64(1), int64(4))
	_ = d.Set(nil, int64(3))
	_ = d.Set(1.5, int64(5))
	if got, _ := Orjson(d); string(got) != `{"1":4,"null":3,"1.5":5}` {
		t.Errorf("non-str keys: %s", got)
	}
}

func TestBytesHashable(t *testing.T) {
	s, err := NewSet(Bytes("a"), Bytes("a"), "a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Len() != 2 || !s.Has(Bytes("a")) {
		t.Fatalf("set %s", Repr(s))
	}
	if got := Repr(Bytes("it's\x00")); got != `b"it's\x00"` {
		t.Fatalf("repr %s", got)
	}
}
