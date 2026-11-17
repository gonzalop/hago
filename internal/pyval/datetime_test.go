package pyval

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

// testdata/datetime.json is recorded from CPython 3.14 (datetime, zoneinfo,
// time.strftime with the C locale).
type dtCase struct {
	ISO    string   `json:"iso"`
	Fold   int      `json:"fold"`
	TZKey  *string  `json:"tzkey"`
	TZOff  *float64 `json:"tzoff"`
	UTC    bool     `json:"utc"`
	Fmt    string   `json:"fmt"`
	Out    string   `json:"out"`
	Repr   string   `json:"repr"`
	Str    string   `json:"str"`
	Off    *float64 `json:"off"`
	TS     *float64 `json:"ts"`
	TZName *string  `json:"tzname"`
	Y      int      `json:"y"`
	M      int      `json:"m"`
	D      int      `json:"d"`
	H      int      `json:"H"`
	Min    int      `json:"M"`
	S      int      `json:"S"`
	US     int      `json:"us"`
}

type dtData struct {
	Strftime []dtCase `json:"strftime"`
	Strptime []struct {
		S, F, Repr, Err string
	} `json:"strptime"`
	Repr  []dtCase `json:"repr"`
	Delta []struct {
		US      int64   `json:"us"`
		Repr    string  `json:"repr"`
		Str     string  `json:"str"`
		Days    int64   `json:"days"`
		Seconds int64   `json:"seconds"`
		Micro   int64   `json:"micro"`
		Total   float64 `json:"total"`
		Half    string  `json:"half"`
		Times   string  `json:"times"`
	} `json:"delta"`
	Arith map[string]any `json:"arith"`
}

func loadDT(t *testing.T) dtData {
	t.Helper()
	b, err := os.ReadFile("testdata/datetime.json")
	if err != nil {
		t.Fatal(err)
	}
	var d dtData
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// build reconstructs the datetime a case describes from its ISO string
// (wall clock only) plus tz and fold.
func (c dtCase) build(t *testing.T) DateTime {
	t.Helper()
	iso := c.ISO
	if len(iso) > 19 {
		if i := strings.LastIndexAny(iso[19:], "+-"); i >= 0 {
			iso = iso[:19+i]
		}
	}
	w, err := time.Parse("2006-01-02T15:04:05.999999", iso)
	if err != nil {
		t.Fatalf("%s: %v", c.ISO, err)
	}
	var tz *TZInfo
	switch {
	case c.UTC:
		tz = UTC
	case c.TZKey != nil:
		if tz, err = ZoneInfo(*c.TZKey); err != nil {
			t.Fatal(err)
		}
	case c.TZOff != nil:
		tz = FixedTZ(int(*c.TZOff))
	}
	dt := NewDateTime(w, tz)
	dt.Fold = c.Fold
	return dt
}

func TestDateTimeRepr(t *testing.T) {
	for _, c := range loadDT(t).Repr {
		dt := c.build(t)
		check := func(what string, got, want any) {
			t.Helper()
			if got != want {
				t.Errorf("%s %s: got %v, want %v", c.ISO, what, got, want)
			}
		}
		check("repr", dt.PyRepr(), c.Repr)
		check("str", dt.PyStr(), c.Str)
		check("isoformat", dt.IsoFormat("T"), c.ISO)
		if c.Off != nil {
			check("utcoffset", dt.UTCOffset(), int(*c.Off))
			check("timestamp", math.Abs(dt.Timestamp()-*c.TS) < 1e-6, true)
		} else {
			check("naive", dt.Naive(), true)
		}
		if c.TZName != nil {
			check("tzname", dt.TZName(), *c.TZName)
		} else {
			check("tzname", dt.TZName(), nil)
		}
		for name, want := range map[string]int{
			"year": c.Y, "month": c.M, "day": c.D, "hour": c.H,
			"minute": c.Min, "second": c.S, "microsecond": c.US, "fold": c.Fold,
		} {
			v, ok := dt.PyGetAttr(name)
			check(name, ok, true)
			check(name, v, int64(want))
		}
	}
}

func TestStrftime(t *testing.T) {
	// %s depends on the process zone; the reference was recorded with
	// TZ=America/New_York.
	ny, err := ZoneInfo("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	saved := LocalZone
	LocalZone = ny
	defer func() { LocalZone = saved }()
	for _, c := range loadDT(t).Strftime {
		if got := Strftime(c.build(t), c.Fmt); got != c.Out {
			t.Errorf("%s %q: got %q, want %q", c.ISO, c.Fmt, got, c.Out)
		}
	}
}

func TestStrptime(t *testing.T) {
	for _, c := range loadDT(t).Strptime {
		dt, err := Strptime(c.S, c.F)
		switch {
		case c.Err != "":
			if err == nil || !strings.HasSuffix(err.Error(), c.Err) {
				t.Errorf("%q %q: got err %v, want %q", c.S, c.F, err, c.Err)
			}
		case err != nil:
			t.Errorf("%q %q: %v", c.S, c.F, err)
		case dt.PyRepr() != c.Repr:
			t.Errorf("%q %q: got %s, want %s", c.S, c.F, dt.PyRepr(), c.Repr)
		}
	}
}

func TestTimeDelta(t *testing.T) {
	for _, c := range loadDT(t).Delta {
		d := NewTimeDelta(0, 0, c.US)
		if d.PyRepr() != c.Repr || d.PyStr() != c.Str {
			t.Errorf("%d: got %s / %s, want %s / %s", c.US, d.PyRepr(), d.PyStr(), c.Repr, c.Str)
		}
		if d.Days != c.Days || d.Seconds != c.Seconds || d.Microseconds != c.Micro {
			t.Errorf("%d: fields %+v", c.US, d)
		}
		if d.TotalSeconds() != c.Total {
			t.Errorf("%d: total_seconds %v, want %v", c.US, d.TotalSeconds(), c.Total)
		}
		for _, op := range []struct {
			op   string
			arg  any
			want string
		}{{"/", int64(2), c.Half}, {"*", 1.5, c.Times}} {
			r, ok, err := d.PyBinary(op.op, op.arg, false)
			if !ok || err != nil {
				t.Errorf("%d %s: ok=%v err=%v", c.US, op.op, ok, err)
				continue
			}
			if got := Repr(r); got != op.want {
				t.Errorf("%d %s %v: got %s, want %s", c.US, op.op, op.arg, got, op.want)
			}
		}
	}
}

func TestDateTimeArith(t *testing.T) {
	want := loadDT(t).Arith
	pac, err := ZoneInfo("US/Pacific")
	if err != nil {
		t.Fatal(err)
	}
	at := func(h, m int, tz *TZInfo) DateTime {
		return NewDateTime(time.Date(2021, 11, 7, h, m, 0, 0, time.UTC), tz)
	}
	a := at(0, 30, pac)
	bin := func(x DateTime, op string, y any) any {
		r, ok, err := x.PyBinary(op, y, false)
		if !ok || err != nil {
			t.Fatalf("%s: ok=%v err=%v", op, ok, err)
		}
		return r
	}
	got := map[string]any{
		"plus_2h":      Repr(bin(a, "+", NewTimeDelta(0, 7200, 0))),
		"diff_same_tz": Repr(bin(at(3, 0, pac), "-", a)),
		"diff_utc":     Repr(bin(at(11, 0, UTC), "-", a)),
		"astz":         a.AsTimezone(UTC).PyRepr(),
		"date":         Repr(mustAttrCall(t, a, "date")),
	}
	eq, _ := at(7, 30, UTC).PyEqual(a)
	got["eq_cross"] = eq
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %v, want %v", k, got[k], w)
		}
	}
}

func mustAttrCall(t *testing.T, v DateTime, name string) any {
	t.Helper()
	m, ok := v.PyGetAttr(name)
	if !ok {
		t.Fatalf("no attribute %s", name)
	}
	r, err := m.(*Func).Fn(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// testdata/format_notype.json: [value, precision, format(value, ".<p>")]
// from CPython.
func TestFormatNoType(t *testing.T) {
	b, err := os.ReadFile("testdata/format_notype.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][3]any
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		v, p, want := c[0].(float64), int(c[1].(float64)), c[2].(string)
		got, err := StrFormat(fmt.Sprintf("{:.%d}", p), []any{v}, nil)
		if err != nil || got != want {
			t.Errorf("format(%v, '.%d') = %q, %v; want %q", v, p, got, err, want)
		}
	}
}
