package pyval

import (
	"math"
	"testing"
)

func TestNamedTupleCompareAndNaN(t *testing.T) {
	a := NewNamedTuple([]string{"k", "v"}, int64(1), float64(2))
	b := NewNamedTuple([]string{"k", "v"}, int64(1), float64(3))
	nanT := NewNamedTuple([]string{"k", "v"}, int64(1), math.NaN())

	if v, ok := a.PyGetAttr("k"); !ok || v != int64(1) {
		t.Fatalf("PyGetAttr(k) = (%v, %v), want (1, true)", v, ok)
	}
	if cmp, unordered, err := Compare("<", a, b); err != nil || unordered || cmp >= 0 {
		t.Fatalf("Compare(a < b) = (%d, %v, %v), want (<0, false, nil)", cmp, unordered, err)
	}
	if _, unordered, err := Compare("<", nanT, a); err != nil || !unordered {
		t.Fatalf("Compare(nanT < a) = (unordered=%v, err=%v), want (true, nil)", unordered, err)
	}
	if _, unordered, err := Compare("<", Tuple{int64(1), math.NaN()}, a); err != nil || !unordered {
		t.Fatalf("Compare(tuple(nan) < a) = (unordered=%v, err=%v), want (true, nil)", unordered, err)
	}
	if _, _, err := Compare("<", a, NewList(int64(1))); err == nil {
		t.Fatal("expected TypeError comparing NamedTuple with List")
	}
}
