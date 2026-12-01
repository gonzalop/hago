package pyval

import (
	"math"
	"math/big"
	"testing"
	"time"
)

func TestTimeDeltaDivFloatEdgeCases(t *testing.T) {
	d := TimeDelta{Days: 1}
	if _, _, err := d.PyBinary("/", math.NaN(), false); err == nil {
		t.Fatal("expected error for TimeDelta / NaN")
	}
	got, ok, err := d.PyBinary("/", math.Inf(1), false)
	if err != nil || !ok || got != (TimeDelta{}) {
		t.Fatalf("TimeDelta / +Inf = (%v, %v, %v), want (0, true, nil)", got, ok, err)
	}
	huge := new(big.Int).Lsh(big.NewInt(1), 100)
	got, ok, err = d.PyBinary("/", huge, false)
	if err != nil || !ok || got != (TimeDelta{}) {
		t.Fatalf("TimeDelta / 2^100 = (%v, %v, %v), want (0, true, nil)", got, ok, err)
	}
}

func TestDateTimeReplaceFoldValidation(t *testing.T) {
	dt := NewDateTime(time.Date(2025, 11, 2, 1, 30, 0, 0, time.UTC), nil)
	rep, ok := dt.PyGetAttr("replace")
	if !ok {
		t.Fatal("missing replace method")
	}
	fn := rep.(*Func)
	if _, err := fn.Fn(nil, []Kwarg{{Name: "fold", Value: int64(2)}}); err == nil {
		t.Fatal("expected ValueError for fold=2")
	}
	if _, err := fn.Fn(nil, []Kwarg{{Name: "fold", Value: int64(-1)}}); err == nil {
		t.Fatal("expected ValueError for fold=-1")
	}
}

func TestFloatIsIntegerLargeAndInf(t *testing.T) {
	check := func(x float64, want bool) {
		t.Helper()
		m, ok := GetAttr(x, "is_integer")
		if !ok {
			t.Fatal("missing is_integer")
		}
		got, err := m.(*Func).Fn(nil, nil)
		if err != nil || got != want {
			t.Fatalf("(%v).is_integer() = (%v, %v), want %v", x, got, err, want)
		}
	}
	check(1e20, true)
	check(-1e20, true)
	check(1.5, false)
	check(math.Inf(1), false)
	check(math.NaN(), false)
}
