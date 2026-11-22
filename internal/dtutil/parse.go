// Package dtutil is homeassistant.util.dt on pyval datetimes: parsing of
// dates, times and durations, and the human-readable age strings.
package dtutil

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

var isoDateTimeRe = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})[T ](\d{1,2}):(\d{1,2})(?::(\d{1,2})(?:\.(\d{1,6})\d{0,6})?)?(Z|[+-]\d{2}(?::?\d{2})?)?$`)

var isoBareDateRe = regexp.MustCompile(`^(\d{4})-?(\d{2})-?(\d{2})$`)

// ParseDatetime is dt_util.parse_datetime: an ISO 8601 date and time,
// naive when it has no offset.
func ParseDatetime(s string) (pyval.DateTime, bool) {
	dt, ok, err := ParseDatetimeErr(s)
	return dt, ok && err == nil
}

// ParseDatetimeErr is ParseDatetime with the ValueError HA's
// parse_datetime raises when the string matches but a field is out of
// range (datetime()'s message).
func ParseDatetimeErr(s string) (pyval.DateTime, bool, error) {
	// ciso8601 also accepts a bare date (midnight, naive).
	if m := isoBareDateRe.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) {
			return pyval.DateTime{}, false, nil
		}
		return pyval.NewDateTime(time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC), nil), true, nil
	}
	m := isoDateTimeRe.FindStringSubmatch(s)
	if m == nil {
		return pyval.DateTime{}, false, nil
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	us := 0
	if m[7] != "" {
		us, _ = strconv.Atoi((m[7] + "00000")[:6])
	}
	y, mo, d := n(1), n(2), n(3)
	if err := checkFields(y, mo, d, n(4), n(5), n(6)); err != nil {
		return pyval.DateTime{}, false, err
	}
	wall := time.Date(y, time.Month(mo), d, n(4), n(5), n(6), us*1000, time.UTC)
	var tz *pyval.TZInfo
	switch z := m[8]; {
	case z == "Z":
		tz = pyval.UTC
	case z != "":
		h, _ := strconv.Atoi(z[1:3])
		mins := 0
		if rest := strings.TrimPrefix(z[3:], ":"); rest != "" {
			mins, _ = strconv.Atoi(rest)
		}
		off := h*3600 + mins*60
		if z[0] == '-' {
			off = -off
		}
		if off <= -86400 || off >= 86400 {
			return pyval.DateTime{}, false, pyval.Errorf("ValueError", "offset must be a timedelta strictly between -timedelta(hours=24) and timedelta(hours=24), not %s",
				pyval.Repr(pyval.NewTimeDelta(0, int64(off), 0)))
		}
		tz = pyval.FixedTZ(off)
	}
	return pyval.NewDateTime(wall, tz), true, nil
}

// checkFields is datetime()'s range checks, in its order.
func checkFields(y, mo, d, h, mi, sec int) error {
	bad := func(format string, args ...any) error { return pyval.Errorf("ValueError", format, args...) }
	switch {
	case y < 1:
		return bad("year %d is out of range", y)
	case mo < 1 || mo > 12:
		return bad("month must be in 1..12, not %d", mo)
	case d < 1 || d > daysIn(y, mo):
		return bad("day %d must be in range 1..%d for month %d in year %d", d, daysIn(y, mo), mo, y)
	case h > 23:
		return bad("hour must be in 0..23, not %d", h)
	case mi > 59:
		return bad("minute must be in 0..59, not %d", mi)
	case sec > 59:
		return bad("second must be in 0..59, not %d", sec)
	}
	return nil
}

func daysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

var isoDateRe = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})$`)

// ParseDate is dt_util.parse_date (strptime with "%Y-%m-%d").
func ParseDate(s string) (pyval.Date, bool) {
	m := isoDateRe.FindStringSubmatch(s)
	if m == nil {
		return pyval.Date{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	if y < 1 || mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) {
		return pyval.Date{}, false
	}
	return pyval.Date{Year: y, Month: time.Month(mo), Day: d}, true
}

// Zone is the tzinfo of a location (dt_util.get_default_time_zone for the
// instance zone); UTC when the zone has no IANA name.
func Zone(loc *time.Location) *pyval.TZInfo {
	if loc == nil || loc == time.UTC {
		return pyval.UTC
	}
	if z, err := pyval.ZoneInfo(loc.String()); err == nil {
		return z
	}
	return pyval.UTC
}
