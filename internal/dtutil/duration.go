package dtutil

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// The duration formats of parse_duration (Django's). STANDARD_DURATION_RE
// takes hours only when two more fields follow, which its lookahead
// expresses; here the alternation does.
var (
	standardDurationRe = regexp.MustCompile(`^(?:(-?\d+) (?:days?, )?)?(-?)(?:(\d+):(\d+):|(\d+):)?(\d+)(?:[.,](\d{1,6})\d{0,6})?$`)
	iso8601DurationRe  = regexp.MustCompile(`^([-+]?)P(?:(\d+(?:[.,]\d+)?)D)?(?:T(?:(\d+(?:[.,]\d+)?)H)?(?:(\d+(?:[.,]\d+)?)M)?(?:(\d+(?:[.,]\d+)?)S)?)?$`)
	postgresIntervalRe = regexp.MustCompile(`^(?:(-?\d+) (?:days? ?))?(?:([-+])?(\d+):(\d\d):(\d\d)(?:\.(\d{1,6}))?)?$`)
)

// ParseDuration is dt_util.parse_duration: Django's standard format
// ("3 days, 10:15:30.5"), ISO 8601 ("P3DT10H15M") and PostgreSQL's
// day-time interval ("3 days 10:15:30"). ok is false when s matches none.
func ParseDuration(s string) (d pyval.TimeDelta, ok bool) {
	var days, sign string
	var parts [][2]string // timedelta keyword, value
	iso := false
	if m := standardDurationRe.FindStringSubmatch(s); m != nil {
		days, sign = m[1], m[2]
		hours, minutes := m[3], m[4]
		if hours == "" {
			minutes = m[5]
		}
		parts = [][2]string{{"hours", hours}, {"minutes", minutes}, {"seconds", m[6]}, {"microseconds", padMicros(m[7])}}
	} else if m := iso8601DurationRe.FindStringSubmatch(s); m != nil {
		iso = true
		sign, days = m[1], m[2]
		parts = [][2]string{{"hours", m[3]}, {"minutes", m[4]}, {"seconds", m[5]}}
	} else if m := postgresIntervalRe.FindStringSubmatch(s); m != nil {
		days, sign = m[1], m[2]
		parts = [][2]string{{"hours", m[3]}, {"minutes", m[4]}, {"seconds", m[5]}, {"microseconds", padMicros(m[6])}}
	} else {
		return d, false
	}
	num := func(v string) float64 {
		f, _ := strconv.ParseFloat(strings.ReplaceAll(v, ",", "."), 64)
		return f
	}
	sgn := 1.0
	if sign == "-" {
		sgn = -1
	}
	daysF := num(days)
	if iso {
		daysF *= sgn
	}
	// days + sign * timedelta(**parts): each one built and rounded on
	// its own, as in Python.
	var kw []pyval.Kwarg
	for _, p := range parts {
		if p[1] != "" {
			kw = append(kw, pyval.Kwarg{Name: p[0], Value: num(p[1])})
		}
	}
	rest, err := pyval.TimeDeltaNew(nil, kw)
	if err != nil {
		return d, false
	}
	whole, err := pyval.TimeDeltaNew([]any{daysF}, nil)
	if err != nil {
		return d, false
	}
	r := rest.(pyval.TimeDelta).Micros()
	if sgn < 0 {
		r.Neg(r)
	}
	total, err := pyval.TimeDeltaNew(nil, []pyval.Kwarg{{Name: "microseconds", Value: r.Add(r, whole.(pyval.TimeDelta).Micros())}})
	if err != nil {
		return d, false
	}
	return total.(pyval.TimeDelta), true
}

// padMicros is microseconds.ljust(6, "0").
func padMicros(s string) string {
	if s == "" {
		return ""
	}
	return (s + "00000")[:6]
}

// ParseTime is dt_util.parse_time: "HH:MM[:SS]", ok false when invalid.
//
// shortcut: the fields are parsed with strconv, so Python int()'s
// underscores and non-ASCII digits are rejected.
func ParseTime(s string) (pyval.Time, bool) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 {
		return pyval.Time{}, false
	}
	var n [3]int
	for i := range min(len(parts), 3) {
		v, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil {
			return pyval.Time{}, false
		}
		n[i] = v
	}
	if n[0] < 0 || n[0] > 23 || n[1] < 0 || n[1] > 59 || n[2] < 0 || n[2] > 59 {
		return pyval.Time{}, false
	}
	return pyval.Time{Hour: n[0], Minute: n[1], Second: n[2]}, true
}

var timeUnits = []string{"year", "month", "day", "hour", "minute", "second"}

var timeFactors = []int64{365 * 24 * 60 * 60, 30 * 24 * 60 * 60, 24 * 60 * 60, 60 * 60, 60, 1}

// TimeString is _get_timestring: seconds as "1 hour 5 minutes", with
// precision units and the last one rounded (0: all units).
func TimeString(timediff int64, precision int) string {
	formatn := func(n int64, unit string) string {
		if n == 1 {
			return "1 " + unit + " "
		}
		return fmt.Sprintf("%d %ss ", n, unit)
	}
	if timediff == 0 {
		return "0 seconds"
	}
	// Round at the last shown unit up front, so it carries into the
	// larger units.
	remainder, cur := timediff, 0
	for _, f := range timeFactors {
		if remainder < f {
			continue
		}
		cur++
		if cur == precision {
			months := timediff % timeFactors[0] / timeFactors[1]
			timediff += roundDiv(remainder, f)*f - remainder
			rounded := timediff % timeFactors[0] / timeFactors[1]
			// 12 months are 5 days short of a year, so rounding to them
			// ends the year.
			if rounded >= 12 && (months < 12 || f == timeFactors[1]) {
				timediff += timeFactors[0] - timediff%timeFactors[0]
			}
			break
		}
		remainder %= f
	}
	var b strings.Builder
	cur = 0
	for i, f := range timeFactors {
		if timediff < f {
			continue
		}
		cur++
		if cur == precision {
			b.WriteString(formatn(roundDiv(timediff, f), timeUnits[i]))
			return strings.TrimRight(b.String(), " ")
		}
		n := timediff / f
		b.WriteString(formatn(n, timeUnits[i]))
		timediff -= n * f
	}
	return strings.TrimRight(b.String(), " ")
}

// roundDiv is round(a / b) on floats, half to even.
func roundDiv(a, b int64) int64 { return int64(math.RoundToEven(float64(a) / float64(b))) }

// ErrFuture and ErrPast are the ValueErrors of get_age and
// get_time_remaining.
var (
	ErrFuture = errors.New("Time value is in the future") //nolint:staticcheck // HA's message
	ErrPast   = errors.New("Time value is in the past")   //nolint:staticcheck // HA's message
)

// Age is get_age: the time from date to now as a string.
func Age(now, date pyval.DateTime, precision int) (string, error) {
	d := roundSeconds(now, date)
	if d < 0 {
		return "", ErrFuture
	}
	return TimeString(d, precision), nil
}

// Remaining is get_time_remaining: the time from now to date.
func Remaining(now, date pyval.DateTime, precision int) (string, error) {
	d := roundSeconds(date, now)
	if d < 0 {
		return "", ErrPast
	}
	return TimeString(d, precision), nil
}

// DeltaString is timedelta_string: the absolute length of d.
func DeltaString(d pyval.TimeDelta, precision int) string {
	return TimeString(int64(math.RoundToEven(math.Abs(d.TotalSeconds()))), precision)
}

// roundSeconds is round((a - b).total_seconds()) of aware datetimes.
func roundSeconds(a, b pyval.DateTime) int64 {
	us := a.Instant().UnixMicro() - b.Instant().UnixMicro()
	return int64(math.RoundToEven(float64(us) / 1e6))
}
