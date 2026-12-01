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

func TestSliceOfStepOverflow(t *testing.T) {
	lst := &List{Items: []any{int64(1), int64(2), int64(3)}}
	got, err := GetItem(lst, SliceSpec{Start: int64(1), Step: int64(math.MaxInt64)})
	if err != nil {
		t.Fatalf("GetItem max step: %v", err)
	}
	if !Equal(got, &List{Items: []any{int64(2)}}) {
		t.Fatalf("got %v, want [2]", got)
	}
	got, err = GetItem(lst, SliceSpec{Start: int64(2), Step: int64(math.MinInt64)})
	if err != nil {
		t.Fatalf("GetItem min step: %v", err)
	}
	if !Equal(got, &List{Items: []any{int64(3)}}) {
		t.Fatalf("got %v, want [3]", got)
	}
}

func TestDateOrdinalAndSubtraction(t *testing.T) {
	d1 := Date{Year: 1970, Month: 1, Day: 1}
	if got := d1.Ordinal(); got != 719163 {
		t.Fatalf("Date(1970,1,1).Ordinal() = %d, want 719163", got)
	}
	d2 := Date{Year: 2025, Month: 1, Day: 1}
	diff, ok, err := d2.PyBinary("-", d1, false)
	if !ok || err != nil {
		t.Fatalf("date subtraction: ok=%v err=%v", ok, err)
	}
	td := diff.(TimeDelta)
	if td.Days != d2.Ordinal()-d1.Ordinal() || td.Days <= 0 {
		t.Fatalf("date subtraction days = %d, want %d", td.Days, d2.Ordinal()-d1.Ordinal())
	}
}

func TestDateTimeSubtractionBeyond292Years(t *testing.T) {
	a := NewDateTime(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), UTC)
	b := NewDateTime(time.Date(1700, 1, 1, 0, 0, 0, 0, time.UTC), UTC)
	diff, ok, err := a.PyBinary("-", b, false)
	if !ok || err != nil {
		t.Fatalf("datetime subtraction: ok=%v err=%v", ok, err)
	}
	td := diff.(TimeDelta)
	wantDays := Date{2025, 1, 1}.Ordinal() - Date{1700, 1, 1}.Ordinal()
	if td.Days != wantDays || td.Seconds != 0 || td.Microseconds != 0 {
		t.Fatalf("2025-1700 = %+v, want Days=%d", td, wantDays)
	}
}

func TestStrftimeHugeWidthCapped(t *testing.T) {
	dt := NewDateTime(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC), UTC)
	got := Strftime(dt, "%9999999999d")
	if len(got) > maxFormatWidth {
		t.Fatalf("Strftime len = %d, want <= %d", len(got), maxFormatWidth)
	}
}

func TestRepeatEmptySequenceHugeCount(t *testing.T) {
	huge := int64(1_000_000_000_000_000_000)
	v, err := Binary("*", NewList(), huge)
	if err != nil || len(v.(*List).Items) != 0 {
		t.Fatalf("[] * 10**18: v=%v err=%v", v, err)
	}
	v, err = Binary("*", Tuple{}, huge)
	if err != nil || len(v.(Tuple)) != 0 {
		t.Fatalf("() * 10**18: v=%v err=%v", v, err)
	}
}

func TestBigOpFloorDivNegative(t *testing.T) {
	x, _ := new(big.Int).SetString("100000000000000000000", 10)
	y := big.NewInt(-3)
	q, err := bigOp("//", x, y)
	if err != nil {
		t.Fatal(err)
	}
	r, err := bigOp("%", x, y)
	if err != nil {
		t.Fatal(err)
	}
	toBig := func(v any) *big.Int {
		switch n := v.(type) {
		case *big.Int:
			return n
		case int64:
			return big.NewInt(n)
		default:
			t.Fatalf("unexpected int type %T", v)
			return nil
		}
	}
	qb, rb := toBig(q), toBig(r)
	check := new(big.Int).Mul(qb, y)
	check.Add(check, rb)
	if check.Cmp(x) != 0 || rb.Sign() >= 0 {
		t.Fatalf("(10**20) // -3 = %v, mod = %v (q*y+r=%v)", qb, rb, check)
	}
}

func TestFormatFieldDigitPrefixedKey(t *testing.T) {
	if _, err := StrFormat("{0foo}", []any{"x"}, nil); err == nil {
		t.Fatal("{0foo} with positional arg succeeded, want KeyError")
	}
	got, err := StrFormat("{0foo}", []any{"x"}, []Kwarg{{Name: "0foo", Value: "kw"}})
	if err != nil || got != "kw" {
		t.Fatalf("{0foo} with kwarg: got=%q err=%v, want kw", got, err)
	}
}
