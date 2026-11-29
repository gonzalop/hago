package pyval

import (
	"math"
	"math/big"
	"slices"
	"testing"
)

func TestPtr(t *testing.T) {
	var nilStr *string
	if got := Ptr(nilStr); got != nil {
		t.Fatalf("Ptr(nil) = %#v, want nil", got)
	}
	s := "hello"
	if got := Ptr(&s); got != "hello" {
		t.Fatalf("Ptr(&s) = %#v, want %q", got, "hello")
	}
	n := 3.5
	if got := Ptr(&n); got != 3.5 {
		t.Fatalf("Ptr(&n) = %#v, want 3.5", got)
	}
	b := true
	if got := Ptr(&b); got != true {
		t.Fatalf("Ptr(&b) = %#v, want true", got)
	}
}

func TestDictOrNone(t *testing.T) {
	var d *Dict
	if got := d.OrNone(); got != nil {
		t.Fatalf("(*Dict)(nil).OrNone() = %#v, want nil", got)
	}
	d = DictOf("a", int64(1))
	if got := d.OrNone(); got != d {
		t.Fatalf("d.OrNone() = %#v, want %#v", got, d)
	}
}

func TestStrListAndStrings(t *testing.T) {
	l := StrList([]string{"a", "b"})
	if len(l.Items) != 2 || l.Items[0] != "a" || l.Items[1] != "b" {
		t.Fatalf("StrList = %#v", l.Items)
	}
	if got := OptStrList(nil); got != nil {
		t.Fatalf("OptStrList(nil) = %#v, want nil", got)
	}
	if got, ok := OptStrList([]string{}).(*List); !ok || len(got.Items) != 0 {
		t.Fatalf("OptStrList(empty) = %#v", got)
	}
	if got := Strings(nil); got != nil {
		t.Fatalf("Strings(nil) = %#v, want nil", got)
	}
	if got := Strings("not a list"); got != nil {
		t.Fatalf("Strings(string) = %#v, want nil", got)
	}
	if got := Strings(NewList("x", int64(1), "y")); !slices.Equal(got, []string{"x", "y"}) {
		t.Fatalf("Strings = %#v, want [x y]", got)
	}
}

func TestDictAccessors(t *testing.T) {
	var nilDict *Dict
	if nilDict.Value("a") != nil || nilDict.HasStr("a") || nilDict.Str("a") != "" {
		t.Fatal("nil dict Value/HasStr/Str failed")
	}
	if s, ok := nilDict.StrOK("a"); ok || s != "" {
		t.Fatalf("nilDict.StrOK = %q, %v", s, ok)
	}
	if sub, ok := nilDict.DictOK("a"); ok || sub != nil {
		t.Fatalf("nilDict.DictOK = %v, %v", sub, ok)
	}
	if !nilDict.BoolOr("a", true) || nilDict.BoolOr("a", false) {
		t.Fatal("nilDict.BoolOr failed")
	}

	sub := DictOf("k", "v")
	d := DictOf("s", "hello", "n", int64(7), "b", false, "nil", nil, "sub", sub)

	if d.Value("s") != "hello" || d.Value("missing") != nil {
		t.Fatal("Value failed")
	}
	if !d.HasStr("nil") || d.HasStr("missing") {
		t.Fatal("HasStr failed")
	}
	if d.Str("s") != "hello" || d.Str("n") != "" || d.Str("missing") != "" {
		t.Fatal("Str failed")
	}
	if s, ok := d.StrOK("s"); !ok || s != "hello" {
		t.Fatalf("StrOK(s) = %q, %v", s, ok)
	}
	if _, ok := d.StrOK("n"); ok {
		t.Fatal("StrOK(n) should be false")
	}
	if got, ok := d.DictOK("sub"); !ok || got != sub {
		t.Fatalf("DictOK(sub) = %v, %v", got, ok)
	}
	if _, ok := d.DictOK("s"); ok {
		t.Fatal("DictOK(s) should be false")
	}
	if d.BoolOr("b", true) != false || d.BoolOr("missing", true) != true || d.BoolOr("n", true) != true {
		t.Fatal("BoolOr failed")
	}
}

func TestPtrEqualAndDeref(t *testing.T) {
	a, b, c := "x", "x", "y"
	if !PtrEqual[string](nil, nil) || PtrEqual(&a, nil) || PtrEqual(nil, &a) {
		t.Fatal("PtrEqual nil cases failed")
	}
	if !PtrEqual(&a, &b) || PtrEqual(&a, &c) {
		t.Fatal("PtrEqual value cases failed")
	}
	if Deref[string](nil, "def") != "def" || Deref(&a, "def") != "x" {
		t.Fatal("Deref failed")
	}
	tr := true
	if Deref[bool](nil, false) || !Deref(&tr, false) {
		t.Fatal("Deref bool failed")
	}
}

func TestPyMathAndPredicates(t *testing.T) {
	nan := math.NaN()
	if Min(3, 2) != 2 || Min(2, 3) != 2 || !math.IsNaN(Min(nan, 2)) || Min(2, nan) != 2 {
		t.Fatal("Min failed")
	}
	if Max(3, 2) != 3 || Max(2, 3) != 3 || !math.IsNaN(Max(nan, 2)) || Max(2, nan) != 2 {
		t.Fatal("Max failed")
	}
	if got := Sum([]float64{1e16, 1, -1e16}); got != 1 {
		t.Fatalf("Sum = %v, want 1", got)
	}
	if got := Mod(-1, 360); got != 359 {
		t.Fatalf("Mod(-1, 360) = %v, want 359", got)
	}
	if got := Mod(0, -5); got != 0 || !math.Signbit(got) {
		t.Fatalf("Mod(0, -5) = %v (signbit=%v), want -0", got, math.Signbit(got))
	}
	if !IsSpace(' ') || !IsSpace(0x1c) || !IsSpace(0x2000) || !IsSpace(0x3000) || IsSpace('a') {
		t.Fatal("IsSpace failed")
	}
	if !IsASCII("abc~") || IsASCII("héllo") {
		t.Fatal("IsASCII failed")
	}
	if got := NormInt(big.NewInt(42)); got != int64(42) {
		t.Fatalf("NormInt(42) = %#v", got)
	}
	huge := new(big.Int).Lsh(big.NewInt(1), 100)
	if got := NormInt(huge); got != huge {
		t.Fatalf("NormInt(huge) = %#v", got)
	}
	if !Identical(1, 1) || Identical([]int{1}, []int{1}) {
		t.Fatal("Identical failed")
	}
}
