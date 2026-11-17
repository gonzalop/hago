package core

import (
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// IsoFormat formats t like Python's datetime.isoformat().
func IsoFormat(t time.Time) string { return pyval.IsoFormat(t) }

// Timestamp returns t as Python's datetime.timestamp() (seconds as float,
// microsecond precision).
func Timestamp(t time.Time) float64 {
	us := t.UnixMicro()
	return float64(us/1_000_000) + float64(us%1_000_000)/1e6
}

// Clock is the time source; tests replace it.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// SystemClock is the real clock, truncated to microseconds like Python's.
var SystemClock Clock = systemClock{}

var datetimeLayouts = []string{
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999-0700",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04Z07:00",
	"2006-01-02T15:04",
}

// ParseDatetime parses an ISO 8601 date and time like dt_util.parse_datetime
// (a space may replace the T). Times without an offset are taken as UTC.
func ParseDatetime(s string) (time.Time, bool) {
	if len(s) > 10 && s[10] == ' ' {
		s = s[:10] + "T" + s[11:]
	}
	for _, l := range datetimeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			if _, off := t.Zone(); off == 0 {
				t = t.UTC()
			}
			return t, true
		}
	}
	return time.Time{}, false
}
