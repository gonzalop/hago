package pyval

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync"
	"time"
)

// TZKind distinguishes Python tzinfo implementations, which differ in repr
// and identity.
type TZKind uint8

// tzinfo kinds.
const (
	TZUTC      TZKind = iota // datetime.timezone.utc
	TZZoneInfo               // zoneinfo.ZoneInfo(key)
	TZFixed                  // datetime.timezone(timedelta)
)

// TZInfo is a Python tzinfo.
type TZInfo struct {
	Kind   TZKind
	Key    string // zoneinfo key
	Offset int    // seconds east of UTC, for TZFixed
	Loc    *time.Location
}

// UTC is datetime.timezone.utc.
var UTC = &TZInfo{Kind: TZUTC, Loc: time.UTC}

var (
	zoneMu    sync.Mutex
	zoneCache = map[string]*TZInfo{}
)

// ZoneInfo returns zoneinfo.ZoneInfo(key); instances are cached per key so
// that identity comparisons behave like Python's.
func ZoneInfo(key string) (*TZInfo, error) {
	zoneMu.Lock()
	defer zoneMu.Unlock()
	if z, ok := zoneCache[key]; ok {
		return z, nil
	}
	loc, err := time.LoadLocation(key)
	if err != nil {
		return nil, Errorf("ZoneInfoNotFoundError", "'No time zone found with key %s'", key)
	}
	z := &TZInfo{Kind: TZZoneInfo, Key: key, Loc: loc}
	zoneCache[key] = z
	return z, nil
}

// FixedTZ returns datetime.timezone(timedelta(seconds=offset)).
func FixedTZ(offset int) *TZInfo {
	if offset == 0 {
		return UTC // timezone(timedelta(0)) is timezone.utc
	}
	return &TZInfo{Kind: TZFixed, Offset: offset, Loc: time.FixedZone("", offset)}
}

// PyType implements Typer.
func (z *TZInfo) PyType() string {
	switch z.Kind {
	case TZZoneInfo:
		return "ZoneInfo"
	}
	return "timezone"
}

// PyRepr implements Reprer.
func (z *TZInfo) PyRepr() string {
	switch z.Kind {
	case TZUTC:
		return "datetime.timezone.utc"
	case TZZoneInfo:
		return "zoneinfo.ZoneInfo(key=" + Repr(z.Key) + ")"
	}
	return "datetime.timezone(" + NewTimeDelta(0, int64(z.Offset), 0).PyRepr() + ")"
}

// PyStr implements Stringer.
func (z *TZInfo) PyStr() string {
	switch z.Kind {
	case TZUTC:
		return "UTC"
	case TZZoneInfo:
		return z.Key
	}
	if z.Offset == 0 {
		return "UTC"
	}
	return "UTC" + formatOffset(z.Offset, ":")
}

// PyEqual implements Equaler.
func (z *TZInfo) PyEqual(other any) (bool, bool) {
	o, ok := other.(*TZInfo)
	if !ok {
		return false, true
	}
	if z.Kind == TZZoneInfo || o.Kind == TZZoneInfo {
		return z == o, true
	}
	return z.offsetFixed() == o.offsetFixed(), true
}

// PyHash implements Hasher.
func (z *TZInfo) PyHash() (any, error) {
	if z.Kind == TZZoneInfo {
		return z, nil
	}
	return tzKey(z.offsetFixed()), nil
}

type tzKey int

func (z *TZInfo) offsetFixed() int {
	if z.Kind == TZUTC {
		return 0
	}
	return z.Offset
}

func formatOffset(off int, sep string) string {
	sign := "+"
	if off < 0 {
		sign = "-"
		off = -off
	}
	s := fmt.Sprintf("%s%02d%s%02d", sign, off/3600, sep, off/60%60)
	if off%60 != 0 {
		s += fmt.Sprintf("%s%02d", sep, off%60)
	}
	return s
}

// TimeDelta is datetime.timedelta, normalised like Python:
// 0 <= Seconds < 86400 and 0 <= Microseconds < 1e6.
type TimeDelta struct {
	Days, Seconds, Microseconds int64
}

const maxDeltaDays = 999999999

// NewTimeDelta normalises days, seconds and microseconds.
func NewTimeDelta(days, seconds, micros int64) TimeDelta {
	return deltaFromMicros(new(big.Int).Add(
		new(big.Int).Mul(big.NewInt(days*86400+seconds), big.NewInt(1_000_000)),
		big.NewInt(micros)))
}

func deltaFromMicros(us *big.Int) TimeDelta {
	day := big.NewInt(86400 * 1_000_000)
	d, r := new(big.Int).DivMod(us, day, new(big.Int))
	s := r.Int64() / 1_000_000
	return TimeDelta{Days: d.Int64(), Seconds: s, Microseconds: r.Int64() % 1_000_000}
}

// Micros returns the total length in microseconds.
func (d TimeDelta) Micros() *big.Int {
	t := big.NewInt(d.Days*86400 + d.Seconds)
	t.Mul(t, big.NewInt(1_000_000))
	return t.Add(t, big.NewInt(d.Microseconds))
}

// Duration converts to a Go duration (saturating).
func (d TimeDelta) Duration() time.Duration {
	us := d.Micros()
	if !us.IsInt64() || math.Abs(float64(us.Int64())) > float64(math.MaxInt64/1000) {
		if us.Sign() < 0 {
			return math.MinInt64
		}
		return math.MaxInt64
	}
	return time.Duration(us.Int64()) * time.Microsecond
}

// TotalSeconds is timedelta.total_seconds().
func (d TimeDelta) TotalSeconds() float64 {
	f, _ := new(big.Rat).SetFrac(d.Micros(), big.NewInt(1_000_000)).Float64()
	return f
}

func (d TimeDelta) check() error {
	if d.Days < -maxDeltaDays || d.Days > maxDeltaDays {
		return Errorf("OverflowError", "days=%d; must have magnitude <= %d", d.Days, maxDeltaDays)
	}
	return nil
}

// PyType implements Typer.
func (TimeDelta) PyType() string { return "timedelta" }

// PyStr implements Stringer.
func (d TimeDelta) PyStr() string {
	s := fmt.Sprintf("%d:%02d:%02d", d.Seconds/3600, d.Seconds/60%60, d.Seconds%60)
	if d.Microseconds != 0 {
		s += fmt.Sprintf(".%06d", d.Microseconds)
	}
	if d.Days != 0 {
		plural := "s"
		if d.Days == 1 || d.Days == -1 {
			plural = ""
		}
		s = fmt.Sprintf("%d day%s, %s", d.Days, plural, s)
	}
	return s
}

// PyRepr implements Reprer.
func (d TimeDelta) PyRepr() string {
	var parts []string
	if d.Days != 0 {
		parts = append(parts, fmt.Sprintf("days=%d", d.Days))
	}
	if d.Seconds != 0 {
		parts = append(parts, fmt.Sprintf("seconds=%d", d.Seconds))
	}
	if d.Microseconds != 0 {
		parts = append(parts, fmt.Sprintf("microseconds=%d", d.Microseconds))
	}
	if len(parts) == 0 {
		return "datetime.timedelta(0)"
	}
	return "datetime.timedelta(" + strings.Join(parts, ", ") + ")"
}

// PyTruthy implements Truther.
func (d TimeDelta) PyTruthy() bool { return d != TimeDelta{} }

// PyEqual implements Equaler.
func (d TimeDelta) PyEqual(other any) (bool, bool) {
	o, ok := other.(TimeDelta)
	return ok && o == d, true
}

// PyCompare implements Orderer.
func (d TimeDelta) PyCompare(other any) (int, bool) {
	o, ok := other.(TimeDelta)
	if !ok {
		return 0, false
	}
	return d.Micros().Cmp(o.Micros()), true
}

// PyHash implements Hasher.
func (d TimeDelta) PyHash() (any, error) { return d, nil }

// PyGetAttr implements Attrer.
func (d TimeDelta) PyGetAttr(name string) (any, bool) {
	switch name {
	case "days":
		return d.Days, true
	case "seconds":
		return d.Seconds, true
	case "microseconds":
		return d.Microseconds, true
	case "total_seconds":
		return method(name, 0, 0, func([]any) (any, error) { return d.TotalSeconds(), nil }), true
	}
	return nil, false
}

// PyBinary implements BinaryOper.
func (d TimeDelta) PyBinary(op string, other any, reflected bool) (any, bool, error) {
	switch op {
	case "neg":
		r := deltaFromMicros(new(big.Int).Neg(d.Micros()))
		return r, true, r.check()
	}
	switch o := other.(type) {
	case TimeDelta:
		a, b := d.Micros(), o.Micros()
		if reflected {
			a, b = b, a
		}
		switch op {
		case "+":
			r := deltaFromMicros(new(big.Int).Add(a, b))
			return r, true, r.check()
		case "-":
			r := deltaFromMicros(new(big.Int).Sub(a, b))
			return r, true, r.check()
		case "/":
			if b.Sign() == 0 {
				return nil, true, Errorf("ZeroDivisionError", "division by zero")
			}
			f, _ := new(big.Rat).SetFrac(a, b).Float64()
			return f, true, nil
		case "//":
			if b.Sign() == 0 {
				return nil, true, Errorf("ZeroDivisionError", "integer division or modulo by zero")
			}
			q, _ := Binary("//", normInt(a), normInt(b))
			return q, true, nil
		case "%":
			if b.Sign() == 0 {
				return nil, true, Errorf("ZeroDivisionError", "integer modulo by zero")
			}
			m, _ := Binary("%", normInt(a), normInt(b))
			mb, _ := asBig(m)
			return deltaFromMicros(mb), true, nil
		}
	case bool, int64, *big.Int:
		ib, _ := asBig(o)
		switch {
		case op == "*":
			r := deltaFromMicros(new(big.Int).Mul(d.Micros(), ib))
			return r, true, r.check()
		case (op == "/" || op == "//") && !reflected:
			if ib.Sign() == 0 {
				return nil, true, Errorf("ZeroDivisionError", "integer division or modulo by zero")
			}
			if op == "//" {
				q, _ := Binary("//", normInt(d.Micros()), normInt(ib))
				qb, _ := asBig(q)
				return deltaFromMicros(qb), true, nil
			}
			r := new(big.Rat).SetFrac(d.Micros(), ib)
			res := deltaFromMicros(roundHalfEven(r))
			return res, true, res.check()
		}
	case float64:
		switch {
		case op == "*":
			return d.mulFloat(o)
		case op == "/" && !reflected:
			return d.divFloat(o)
		}
	}
	return nil, false, nil
}

func (d TimeDelta) mulFloat(f float64) (any, bool, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, true, ValueError("cannot convert float %s to integer", Repr(f))
	}
	r := new(big.Rat).Mul(new(big.Rat).SetInt(d.Micros()), new(big.Rat).SetFloat64(f))
	res := deltaFromMicros(roundHalfEven(r))
	return res, true, res.check()
}

func (d TimeDelta) divFloat(f float64) (any, bool, error) {
	if math.IsNaN(f) {
		return nil, true, ValueError("cannot convert float NaN to integer")
	}
	if math.IsInf(f, 0) {
		return TimeDelta{}, true, nil
	}
	if f == 0 {
		return nil, true, Errorf("ZeroDivisionError", "division by zero")
	}
	r := new(big.Rat).Quo(new(big.Rat).SetInt(d.Micros()), new(big.Rat).SetFloat64(f))
	res := deltaFromMicros(roundHalfEven(r))
	return res, true, res.check()
}

func roundHalfEven(r *big.Rat) *big.Int {
	n, d := r.Num(), r.Denom()
	q, m := new(big.Int).DivMod(n, d, new(big.Int))
	twice := new(big.Int).Mul(m, big.NewInt(2))
	switch c := twice.Cmp(d); {
	case c > 0, c == 0 && q.Bit(0) == 1:
		q.Add(q, big.NewInt(1))
	}
	return q
}

// Date is datetime.date.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

func dateOf(t time.Time) Date { y, m, d := t.Date(); return Date{y, m, d} }

func (d Date) time() time.Time { return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC) }

const ordinalEpochUnix = -62135596800 // 0001-01-01T00:00:00Z

// Ordinal is date.toordinal() (0001-01-01 is 1).
func (d Date) Ordinal() int64 {
	return (d.time().Unix()-ordinalEpochUnix)/86400 + 1
}

// PyType implements Typer.
func (Date) PyType() string { return "date" }

// PyStr implements Stringer.
func (d Date) PyStr() string { return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day) }

// PyRepr implements Reprer.
func (d Date) PyRepr() string {
	return fmt.Sprintf("datetime.date(%d, %d, %d)", d.Year, d.Month, d.Day)
}

// PyEqual implements Equaler.
func (d Date) PyEqual(other any) (bool, bool) {
	o, ok := other.(Date)
	return ok && o == d, true
}

// PyCompare implements Orderer.
func (d Date) PyCompare(other any) (int, bool) {
	o, ok := other.(Date)
	if !ok {
		return 0, false
	}
	return d.time().Compare(o.time()), true
}

// PyHash implements Hasher.
func (d Date) PyHash() (any, error) { return d, nil }

func checkYear(t time.Time) error {
	if t.Year() < 1 || t.Year() > 9999 {
		return Errorf("OverflowError", "date value out of range")
	}
	return nil
}

// PyBinary implements BinaryOper.
func (d Date) PyBinary(op string, other any, reflected bool) (any, bool, error) {
	switch o := other.(type) {
	case TimeDelta:
		if op == "+" || (op == "-" && !reflected) {
			days := o.Days
			if op == "-" {
				days = -days
			}
			t := d.time().AddDate(0, 0, int(days))
			return dateOf(t), true, checkYear(t)
		}
	case Date:
		if op == "-" {
			a, b := d, o
			if reflected {
				a, b = b, a
			}
			return NewTimeDelta(a.Ordinal()-b.Ordinal(), 0, 0), true, nil
		}
	}
	return nil, false, nil
}

// PyGetAttr implements Attrer.
func (d Date) PyGetAttr(name string) (any, bool) {
	switch name {
	case "year":
		return int64(d.Year), true
	case "month":
		return int64(d.Month), true
	case "day":
		return int64(d.Day), true
	case "isoformat":
		return method(name, 0, 0, func([]any) (any, error) { return d.PyStr(), nil }), true
	case "weekday":
		return method(name, 0, 0, func([]any) (any, error) { return int64((d.time().Weekday() + 6) % 7), nil }), true
	case "isoweekday":
		return method(name, 0, 0, func([]any) (any, error) { return int64((d.time().Weekday()+6)%7 + 1), nil }), true
	case "toordinal":
		return method(name, 0, 0, func([]any) (any, error) { return d.Ordinal(), nil }), true
	case "strftime":
		return method(name, 1, 1, func(a []any) (any, error) {
			f, ok := a[0].(string)
			if !ok {
				return nil, TypeError("strftime() argument 1 must be str, not %s", QualName(a[0]))
			}
			return Strftime(NewDateTime(d.time(), nil), f), nil
		}), true
	case "replace":
		return &Func{Name: name, Fn: func(args []any, kwargs []Kwarg) (any, error) {
			v, err := BindArgs("replace", args, kwargs, []string{"year", "month", "day"}, []any{int64(d.Year), int64(d.Month), int64(d.Day)})
			if err != nil {
				return nil, err
			}
			y, _ := AsIndex(v[0])
			m, _ := AsIndex(v[1])
			dd, _ := AsIndex(v[2])
			if err := validDate(y, m, dd); err != nil {
				return nil, err
			}
			return Date{y, time.Month(m), dd}, nil
		}}, true
	}
	return nil, false
}

func validDate(y, m, d int) error {
	if y < 1 || y > 9999 {
		return ValueError("year %d is out of range", y)
	}
	if m < 1 || m > 12 {
		return ValueError("month must be in 1..12")
	}
	if d < 1 || d > time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day() {
		return ValueError("day %d must be in range 1..%d for month %d in year %d", d, time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day(), m, y)
	}
	return nil
}

// Time is datetime.time (naive or with a tzinfo).
type Time struct {
	Hour, Minute, Second, Micro int
	TZ                          *TZInfo
}

// PyType implements Typer.
func (Time) PyType() string { return "time" }

func (t Time) iso() string {
	s := fmt.Sprintf("%02d:%02d:%02d", t.Hour, t.Minute, t.Second)
	if t.Micro != 0 {
		s += fmt.Sprintf(".%06d", t.Micro)
	}
	if t.TZ != nil && t.TZ.Kind != TZZoneInfo {
		s += formatOffset(t.TZ.offsetFixed(), ":")
	}
	return s
}

// PyStr implements Stringer.
func (t Time) PyStr() string { return t.iso() }

// PyRepr implements Reprer.
func (t Time) PyRepr() string {
	parts := []string{fmt.Sprint(t.Hour), fmt.Sprint(t.Minute)}
	if t.Second != 0 || t.Micro != 0 {
		parts = append(parts, fmt.Sprint(t.Second))
	}
	if t.Micro != 0 {
		parts = append(parts, fmt.Sprint(t.Micro))
	}
	s := "datetime.time(" + strings.Join(parts, ", ")
	if t.TZ != nil {
		s += ", tzinfo=" + t.TZ.PyRepr()
	}
	return s + ")"
}

func (t Time) micros() int64 {
	return int64(t.Hour)*3_600_000_000 + int64(t.Minute)*60_000_000 + int64(t.Second)*1_000_000 + int64(t.Micro)
}

// PyEqual implements Equaler.
func (t Time) PyEqual(other any) (bool, bool) {
	o, ok := other.(Time)
	return ok && o.micros() == t.micros() && (o.TZ == nil) == (t.TZ == nil), true
}

// PyCompare implements Orderer.
func (t Time) PyCompare(other any) (int, bool) {
	o, ok := other.(Time)
	if !ok {
		return 0, false
	}
	a, b := t.micros(), o.micros()
	switch {
	case a < b:
		return -1, true
	case a > b:
		return 1, true
	}
	return 0, true
}

// PyHash implements Hasher.
func (t Time) PyHash() (any, error) { return t.micros(), nil }

// PyGetAttr implements Attrer.
func (t Time) PyGetAttr(name string) (any, bool) {
	switch name {
	case "hour":
		return int64(t.Hour), true
	case "minute":
		return int64(t.Minute), true
	case "second":
		return int64(t.Second), true
	case "microsecond":
		return int64(t.Micro), true
	case "tzinfo":
		if t.TZ == nil {
			return nil, true
		}
		return t.TZ, true
	case "isoformat":
		return method(name, 0, 0, func([]any) (any, error) { return t.iso(), nil }), true
	case "strftime":
		return method(name, 1, 1, func(a []any) (any, error) {
			f, _ := a[0].(string)
			return Strftime(NewDateTime(time.Date(1900, 1, 1, t.Hour, t.Minute, t.Second, t.Micro*1000, time.UTC), t.TZ), f), nil
		}), true
	}
	return nil, false
}

// DateTime is datetime.datetime: a wall-clock time plus an optional tzinfo
// (nil means naive) and Python's fold.
type DateTime struct {
	wall time.Time // wall clock fields stored in UTC
	TZ   *TZInfo
	Fold int
}

// NewDateTime builds a datetime from t's wall clock in t's location. With a
// nil tz the result is naive.
func NewDateTime(t time.Time, tz *TZInfo) DateTime {
	y, mo, d := t.Date()
	h, mi, s := t.Clock()
	wall := time.Date(y, mo, d, h, mi, s, t.Nanosecond()/1000*1000, time.UTC)
	return DateTime{wall: wall, TZ: tz}
}

// FromInstant converts an instant to an aware datetime in tz.
func FromInstant(t time.Time, tz *TZInfo) DateTime {
	l := t.In(tz.Loc)
	dt := NewDateTime(l, tz)
	if tz.Kind == TZZoneInfo {
		if insts := wallInstants(dt.wall, tz.Loc); len(insts) == 2 && t.Unix() == insts[1].Unix() {
			dt.Fold = 1
		}
	}
	return dt
}

// Wall returns the wall clock fields (location UTC).
func (dt DateTime) Wall() time.Time { return dt.wall }

// Naive reports whether dt has no tzinfo.
func (dt DateTime) Naive() bool { return dt.TZ == nil }

// wallInstants lists instants whose local wall clock in loc equals wall.
func wallInstants(wall time.Time, loc *time.Location) []time.Time {
	var out []time.Time
	seen := map[int]bool{}
	for _, probe := range []time.Duration{-36 * time.Hour, 0, 36 * time.Hour} {
		_, off := wall.Add(probe).In(loc).Zone()
		if seen[off] {
			continue
		}
		seen[off] = true
		inst := wall.Add(-time.Duration(off) * time.Second)
		if l := inst.In(loc); l.Year() == wall.Year() && l.YearDay() == wall.YearDay() && l.Hour() == wall.Hour() && l.Minute() == wall.Minute() && l.Second() == wall.Second() {
			out = append(out, inst)
		}
	}
	if len(out) == 2 && out[1].Before(out[0]) {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

// UTCOffset returns the offset in seconds (0 for naive).
func (dt DateTime) UTCOffset() int {
	if dt.TZ == nil {
		return 0
	}
	switch dt.TZ.Kind {
	case TZUTC:
		return 0
	case TZFixed:
		return dt.TZ.Offset
	}
	_, off := dt.zoneRef().Zone()
	return off
}

// zoneRef returns, for a zoneinfo datetime, a moment in dt.TZ.Loc whose
// zone (name, offset, DST flag) is the one Python picks for dt's wall clock.
func (dt DateTime) zoneRef() time.Time {
	insts := wallInstants(dt.wall, dt.TZ.Loc)
	switch len(insts) {
	case 1:
		return insts[0].In(dt.TZ.Loc)
	case 2:
		return insts[dt.Fold].In(dt.TZ.Loc)
	}
	// Gap: fold 0 uses the zone before the transition, fold 1 after.
	probe := -36 * time.Hour
	if dt.Fold == 1 {
		probe = 36 * time.Hour
	}
	return dt.wall.Add(probe).In(dt.TZ.Loc)
}

// isDST is the tm_isdst Python puts in timetuple(): -1 when tzinfo.dst()
// is None (naive, timezone), else whether dst() is non-zero.
func (dt DateTime) isDST() int {
	if dt.TZ == nil || dt.TZ.Kind != TZZoneInfo {
		return -1
	}
	if dt.zoneRef().IsDST() {
		return 1
	}
	return 0
}

// Instant returns the moment dt denotes (naive datetimes are taken as UTC).
func (dt DateTime) Instant() time.Time {
	return dt.wall.Add(-time.Duration(dt.UTCOffset()) * time.Second)
}

// TZName is datetime.tzname().
func (dt DateTime) TZName() any {
	if dt.TZ == nil {
		return nil
	}
	switch dt.TZ.Kind {
	case TZUTC:
		return "UTC"
	case TZFixed:
		return dt.TZ.PyStr()
	}
	name, _ := dt.zoneRef().Zone()
	return name
}

// IsoFormat is datetime.isoformat(sep).
func (dt DateTime) IsoFormat(sep string) string {
	w := dt.wall
	s := fmt.Sprintf("%04d-%02d-%02d%s%02d:%02d:%02d", w.Year(), w.Month(), w.Day(), sep, w.Hour(), w.Minute(), w.Second())
	if us := w.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	if dt.TZ != nil {
		s += formatOffset(dt.UTCOffset(), ":")
	}
	return s
}

// PyType implements Typer.
func (DateTime) PyType() string { return "datetime" }

// PyStr implements Stringer.
func (dt DateTime) PyStr() string { return dt.IsoFormat(" ") }

// PyRepr implements Reprer.
func (dt DateTime) PyRepr() string {
	w := dt.wall
	parts := []any{w.Year(), int(w.Month()), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond() / 1000}
	if parts[6] == 0 {
		parts = parts[:6]
		if parts[5] == 0 {
			parts = parts[:5]
		}
	}
	strs := make([]string, len(parts))
	for i, p := range parts {
		strs[i] = fmt.Sprint(p)
	}
	s := "datetime.datetime(" + strings.Join(strs, ", ")
	if dt.Fold == 1 {
		s += ", fold=1"
	}
	if dt.TZ != nil {
		s += ", tzinfo=" + dt.TZ.PyRepr()
	}
	return s + ")"
}

func sameTZ(a, b *TZInfo) bool {
	if a == b {
		return true
	}
	return a != nil && b != nil && a.Kind != TZZoneInfo && b.Kind != TZZoneInfo && a.Kind == b.Kind && a.Offset == b.Offset
}

// PyEqual implements Equaler.
func (dt DateTime) PyEqual(other any) (bool, bool) {
	o, ok := other.(DateTime)
	if !ok {
		return false, true
	}
	if (dt.TZ == nil) != (o.TZ == nil) {
		return false, true
	}
	if dt.TZ == nil || sameTZ(dt.TZ, o.TZ) {
		return dt.wall.Equal(o.wall), true
	}
	return dt.Instant().Equal(o.Instant()), true
}

// PyCompare implements Orderer. Mixing naive and aware raises TypeError,
// which the caller reports as unsupported.
func (dt DateTime) PyCompare(other any) (int, bool) {
	o, ok := other.(DateTime)
	if !ok || (dt.TZ == nil) != (o.TZ == nil) {
		return 0, false
	}
	if dt.TZ == nil || sameTZ(dt.TZ, o.TZ) {
		return dt.wall.Compare(o.wall), true
	}
	return dt.Instant().Compare(o.Instant()), true
}

// PyHash implements Hasher.
func (dt DateTime) PyHash() (any, error) {
	if dt.TZ == nil {
		return dt.wall, nil
	}
	return dt.Instant().UTC(), nil
}

// AddDelta adds a timedelta with wall-clock arithmetic (fold reset).
func (dt DateTime) AddDelta(d TimeDelta) (DateTime, error) {
	w := dt.wall.AddDate(0, 0, int(d.Days)).Add(time.Duration(d.Seconds)*time.Second + time.Duration(d.Microseconds)*time.Microsecond)
	if err := checkYear(w); err != nil {
		return DateTime{}, err
	}
	return DateTime{wall: w, TZ: dt.TZ}, nil
}

// PyBinary implements BinaryOper.
func (dt DateTime) PyBinary(op string, other any, reflected bool) (any, bool, error) {
	switch o := other.(type) {
	case TimeDelta:
		if op == "+" {
			r, err := dt.AddDelta(o)
			return r, true, err
		}
		if op == "-" && !reflected {
			neg := deltaFromMicros(new(big.Int).Neg(o.Micros()))
			r, err := dt.AddDelta(neg)
			return r, true, err
		}
	case DateTime:
		if op != "-" {
			return nil, false, nil
		}
		a, b := dt, o
		if reflected {
			a, b = b, a
		}
		if (a.TZ == nil) != (b.TZ == nil) {
			return nil, true, TypeError("can't subtract offset-naive and offset-aware datetimes")
		}
		var t1, t2 time.Time
		if a.TZ == nil || sameTZ(a.TZ, b.TZ) {
			t1, t2 = a.wall, b.wall
		} else {
			t1, t2 = a.Instant(), b.Instant()
		}
		sec := t1.Unix() - t2.Unix()
		nsec := int64(t1.Nanosecond() - t2.Nanosecond())
		if nsec < 0 {
			sec--
			nsec += 1e9
		}
		return NewTimeDelta(0, sec, nsec/1000), true, nil
	}
	return nil, false, nil
}

// Timestamp is datetime.timestamp().
func (dt DateTime) Timestamp() float64 {
	us := dt.Instant().UnixMicro()
	return float64(us/1_000_000) + float64(us%1_000_000)/1e6
}

// LocalZone is the zone used by astimezone() without arguments and by
// naive datetime.timestamp(); hago sets it to the instance time zone.
var LocalZone = UTC

// AsTimezone is datetime.astimezone(tz).
func (dt DateTime) AsTimezone(tz *TZInfo) DateTime {
	inst := dt.Instant()
	if dt.TZ == nil {
		inst = NewDateTime(dt.wall, LocalZone).Instant()
	}
	return FromInstant(inst, tz)
}

// PyGetAttr implements Attrer.
func (dt DateTime) PyGetAttr(name string) (any, bool) {
	w := dt.wall
	switch name {
	case "year":
		return int64(w.Year()), true
	case "month":
		return int64(w.Month()), true
	case "day":
		return int64(w.Day()), true
	case "hour":
		return int64(w.Hour()), true
	case "minute":
		return int64(w.Minute()), true
	case "second":
		return int64(w.Second()), true
	case "microsecond":
		return int64(w.Nanosecond() / 1000), true
	case "fold":
		return int64(dt.Fold), true
	case "tzinfo":
		if dt.TZ == nil {
			return nil, true
		}
		return dt.TZ, true
	}
	m := func(lo, hi int, fn func([]any) (any, error)) (any, bool) { return method(name, lo, hi, fn), true }
	switch name {
	case "date":
		return m(0, 0, func([]any) (any, error) { return dateOf(w), nil })
	case "time":
		return m(0, 0, func([]any) (any, error) {
			return Time{w.Hour(), w.Minute(), w.Second(), w.Nanosecond() / 1000, nil}, nil
		})
	case "timetz":
		return m(0, 0, func([]any) (any, error) {
			return Time{w.Hour(), w.Minute(), w.Second(), w.Nanosecond() / 1000, dt.TZ}, nil
		})
	case "isoformat":
		return &Func{Name: name, Fn: func(args []any, kwargs []Kwarg) (any, error) {
			v, err := BindArgs("isoformat", args, kwargs, []string{"sep", "timespec"}, []any{"T", "auto"})
			if err != nil {
				return nil, err
			}
			sep, _ := v[0].(string)
			return dt.isoTimespec(sep, Str(v[1]))
		}}, true
	case "timestamp":
		return m(0, 0, func([]any) (any, error) { return dt.Timestamp(), nil })
	case "weekday":
		return m(0, 0, func([]any) (any, error) { return int64((w.Weekday() + 6) % 7), nil })
	case "isoweekday":
		return m(0, 0, func([]any) (any, error) { return int64((w.Weekday()+6)%7 + 1), nil })
	case "toordinal":
		return m(0, 0, func([]any) (any, error) { return dateOf(w).Ordinal(), nil })
	case "utcoffset":
		return m(0, 0, func([]any) (any, error) {
			if dt.TZ == nil {
				return nil, nil
			}
			return NewTimeDelta(0, int64(dt.UTCOffset()), 0), nil
		})
	case "tzname":
		return m(0, 0, func([]any) (any, error) { return dt.TZName(), nil })
	case "strftime":
		return m(1, 1, func(a []any) (any, error) {
			f, ok := a[0].(string)
			if !ok {
				return nil, TypeError("strftime() argument 1 must be str, not %s", QualName(a[0]))
			}
			return Strftime(dt, f), nil
		})
	case "astimezone":
		return m(0, 1, func(a []any) (any, error) {
			tz := LocalZone
			if len(a) == 1 && a[0] != nil {
				z, ok := a[0].(*TZInfo)
				if !ok {
					return nil, TypeError("tzinfo argument must be None or of a tzinfo subclass, not type '%s'", QualName(a[0]))
				}
				tz = z
			}
			return dt.AsTimezone(tz), nil
		})
	case "replace":
		return &Func{Name: name, Fn: dt.replace}, true
	}
	return nil, false
}

func (dt DateTime) isoTimespec(sep, spec string) (string, error) {
	w := dt.wall
	var s string
	switch spec {
	case "auto":
		return dt.IsoFormat(sep), nil
	case "hours":
		s = fmt.Sprintf("%02d", w.Hour())
	case "minutes":
		s = fmt.Sprintf("%02d:%02d", w.Hour(), w.Minute())
	case "seconds":
		s = fmt.Sprintf("%02d:%02d:%02d", w.Hour(), w.Minute(), w.Second())
	case "milliseconds":
		s = fmt.Sprintf("%02d:%02d:%02d.%03d", w.Hour(), w.Minute(), w.Second(), w.Nanosecond()/1_000_000)
	case "microseconds":
		s = fmt.Sprintf("%02d:%02d:%02d.%06d", w.Hour(), w.Minute(), w.Second(), w.Nanosecond()/1000)
	default:
		return "", ValueError("Unknown timespec value")
	}
	s = fmt.Sprintf("%04d-%02d-%02d%s%s", w.Year(), w.Month(), w.Day(), sep, s)
	if dt.TZ != nil {
		s += formatOffset(dt.UTCOffset(), ":")
	}
	return s, nil
}

func (dt DateTime) replace(args []any, kwargs []Kwarg) (any, error) {
	w := dt.wall
	var tz any
	if dt.TZ != nil {
		tz = dt.TZ
	}
	v, err := BindArgs("replace", args, kwargs,
		[]string{"year", "month", "day", "hour", "minute", "second", "microsecond", "tzinfo", "fold"},
		[]any{int64(w.Year()), int64(w.Month()), int64(w.Day()), int64(w.Hour()), int64(w.Minute()), int64(w.Second()), int64(w.Nanosecond() / 1000), tz, int64(dt.Fold)})
	if err != nil {
		return nil, err
	}
	n := make([]int, 7)
	for i := range 7 {
		x, ok := AsIndex(v[i])
		if !ok {
			return nil, TypeError("'%s' object cannot be interpreted as an integer", QualName(v[i]))
		}
		n[i] = x
	}
	if err := validDate(n[0], n[1], n[2]); err != nil {
		return nil, err
	}
	if n[3] < 0 || n[3] > 23 || n[4] < 0 || n[4] > 59 || n[5] < 0 || n[5] > 59 || n[6] < 0 || n[6] > 999999 {
		return nil, ValueError("hour must be in 0..23")
	}
	var ntz *TZInfo
	if v[7] != nil {
		z, ok := v[7].(*TZInfo)
		if !ok {
			return nil, TypeError("tzinfo argument must be None or of a tzinfo subclass, not type '%s'", QualName(v[7]))
		}
		ntz = z
	}
	fold, ok := AsIndex(v[8])
	if !ok {
		return nil, TypeError("'%s' object cannot be interpreted as an integer", QualName(v[8]))
	}
	if fold != 0 && fold != 1 {
		return nil, ValueError("fold must be either 0 or 1")
	}
	return DateTime{wall: time.Date(n[0], time.Month(n[1]), n[2], n[3], n[4], n[5], n[6]*1000, time.UTC), TZ: ntz, Fold: fold}, nil
}
