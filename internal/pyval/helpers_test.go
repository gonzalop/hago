package pyval

import (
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
