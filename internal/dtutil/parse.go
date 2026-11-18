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
	// ciso8601 also accepts a bare date (midnight, naive).
	if m := isoBareDateRe.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) {
			return pyval.DateTime{}, false
		}
		return pyval.NewDateTime(time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC), nil), true
	}
	m := isoDateTimeRe.FindStringSubmatch(s)
	if m == nil {
		return pyval.DateTime{}, false
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	us := 0
	if m[7] != "" {
		us, _ = strconv.Atoi((m[7] + "00000")[:6])
	}
	y, mo, d := n(1), n(2), n(3)
	if mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) || n(4) > 23 || n(5) > 59 || n(6) > 59 {
		return pyval.DateTime{}, false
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
		tz = pyval.FixedTZ(off)
	}
	return pyval.NewDateTime(wall, tz), true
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
