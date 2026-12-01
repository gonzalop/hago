package recorderws

import (
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// weekdays is WEEKDAYS.
var weekdays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// maxCalendarOffset bounds calendar.offset to stay safely within time.Duration
// (math.MaxInt64/time.Hour == 2562047) and avoid signed integer overflow.
const maxCalendarOffset = 2000000

// periodFields is PERIOD_SCHEMA.
var periodFields = []schema.Field{
	schema.F(schema.Exclusive("calendar", "period"), schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("period"), schema.AnyLiteral("hour", "day", "week", "month", "year")),
		schema.F(schema.Optional("offset"), schema.All(schema.Int, schema.Range(schema.RangeOpts{Min: int64(-maxCalendarOffset), Max: int64(maxCalendarOffset)}))),
		schema.F(schema.Optional("first_weekday"), schema.AnyLiteral("mon", "tue", "wed", "thu", "fri", "sat", "sun")),
	).Validate),
	schema.F(schema.Exclusive("fixed_period", "period"), schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("start_time"), schema.Datetime),
		schema.F(schema.Optional("end_time"), schema.Datetime),
	).Validate),
	schema.F(schema.Exclusive("rolling_window", "period"), schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("duration"), schema.TimePeriodDict),
		schema.F(schema.Optional("offset"), schema.TimePeriodDict),
	).Validate),
}

func dictOf(v any) *pyval.Dict {
	d, _ := v.(*pyval.Dict)
	return d
}

func durationOf(d *pyval.Dict, k string) (time.Duration, bool) {
	v, ok := d.GetStr(k)
	if !ok {
		return 0, false
	}
	td, ok := v.(pyval.TimeDelta)
	return td.Duration(), ok
}

// resolvePeriod is resolve_period: nil is an open end.
func (a *api) resolvePeriod(m *wsapi.Msg) (*time.Time, *time.Time) {
	now := a.h.Now().UTC().Truncate(time.Microsecond)
	loc := a.h.TimeZone()
	if cal := dictOf(m.Get("calendar")); cal != nil {
		var offset int
		if v, ok := cal.GetStr("offset"); ok {
			o, _ := v.(int64)
			o = max(-maxCalendarOffset, min(maxCalendarOffset, o))
			offset = int(o)
		}
		p, _ := cal.GetStr("period")
		l := now.In(loc)
		day := func(y int, mo time.Month, d int) time.Time { return time.Date(y, mo, d, 0, 0, 0, 0, loc) }
		var start, end time.Time
		switch p {
		case "hour":
			start = startOfLocalHour(now, loc)
			switch {
			case offset > 0:
				start = localHoursLater(start, offset, loc)
			case offset < 0:
				start = localHoursEarlier(start, -offset, loc)
			}
			end = localHoursLater(start, 1, loc)
		case "day":
			start = day(l.Year(), l.Month(), l.Day()+offset)
			end = day(l.Year(), l.Month(), l.Day()+offset+1)
		case "week":
			first := 0
			if v, ok := cal.GetStr("first_weekday"); ok {
				s, _ := v.(string)
				first = slices.Index(weekdays, s)
			}
			wd := (int(l.Weekday()) + 6) % 7
			back := ((wd-first)%7 + 7) % 7
			d := l.Day() - back + offset*7
			start = day(l.Year(), l.Month(), d)
			end = day(l.Year(), l.Month(), d+7)
		case "month":
			n := int(l.Month()) - 1 + offset
			y := l.Year() + floorDiv(n, 12)
			mo := time.Month(n - floorDiv(n, 12)*12 + 1)
			start = day(y, mo, 1)
			next := start.AddDate(0, 0, 31)
			end = day(next.Year(), next.Month(), 1)
		default: // year
			start = day(l.Year()+offset, 1, 1)
			next := start.AddDate(0, 0, 366)
			end = day(next.Year(), next.Month(), 1)
		}
		s, e := start.UTC(), end.UTC()
		return &s, &e
	}
	if fp := dictOf(m.Get("fixed_period")); fp != nil {
		var start, end *time.Time
		if v, ok := fp.GetStr("start_time"); ok {
			t := a.asUTC(v.(pyval.DateTime))
			start = &t
		}
		if v, ok := fp.GetStr("end_time"); ok {
			t := a.asUTC(v.(pyval.DateTime))
			end = &t
		}
		return start, end
	}
	if rw := dictOf(m.Get("rolling_window")); rw != nil {
		d, _ := durationOf(rw, "duration")
		start := now.Add(-d)
		end := start.Add(d)
		if off, ok := durationOf(rw, "offset"); ok && off != 0 {
			start, end = start.Add(off), end.Add(off)
		}
		return &start, &end
	}
	return nil, nil
}

func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

func offsetAt(t time.Time, loc *time.Location) int {
	_, off := t.In(loc).Zone()
	return off
}

// sinceTop is the minutes, seconds and microseconds of the local time.
func sinceTop(t time.Time, loc *time.Location) time.Duration {
	l := t.In(loc)
	return time.Duration(l.Minute())*time.Minute + time.Duration(l.Second())*time.Second +
		time.Duration(l.Nanosecond()/1000)*time.Microsecond
}

// utcOffsetChange is _utc_offset_change: when the offset changes between
// low and high (one change, after low, no later than high).
func utcOffsetChange(low, high time.Time, loc *time.Location) time.Time {
	offset := offsetAt(high, loc)
	for high.Sub(low) > time.Second {
		middle := low.Add(halfMicros(high.Sub(low)))
		if offsetAt(middle, loc) == offset {
			high = middle
		} else {
			low = middle
		}
	}
	// Offset changes happen on whole seconds.
	return high.Truncate(time.Second)
}

// halfMicros is timedelta / 2 (rounded half to even in microseconds).
func halfMicros(d time.Duration) time.Duration {
	us := d.Microseconds()
	h := us / 2
	if us%2 != 0 && h%2 != 0 {
		h++
	}
	return time.Duration(h) * time.Microsecond
}

// startOfLocalHour is _start_of_local_hour.
func startOfLocalHour(utc time.Time, loc *time.Location) time.Time {
	start := utc.Add(-sinceTop(utc, loc))
	if offsetAt(start, loc) != offsetAt(utc, loc) {
		return utcOffsetChange(start, utc, loc)
	}
	return start
}

const offsetScanStep = 24 * time.Hour

func floorHours(d time.Duration) int {
	h := int(d / time.Hour)
	if d%time.Hour != 0 && d < 0 {
		h--
	}
	return h
}

// localHoursLater is _local_hours_later.
func localHoursLater(start time.Time, hours int, loc *time.Location) time.Time {
	for {
		offset := offsetAt(start, loc)
		nextTop := start.Add(-sinceTop(start, loc)).Add(time.Hour)
		target := nextTop.Add(time.Duration(hours-1) * time.Hour)
		low := start
		var high time.Time
		changed := false
		for low.Before(target) {
			high = low.Add(offsetScanStep)
			if high.After(target) {
				high = target
			}
			if offsetAt(high, loc) != offset {
				changed = true
				break
			}
			low = high
		}
		if !changed {
			return target
		}
		start = utcOffsetChange(low, high, loc)
		// Skip the hours that started before the offset change, and the change.
		hours -= max(0, -floorHours(nextTop.Sub(start))) + 1
		if hours == 0 {
			return start
		}
	}
}

// localHoursEarlier is _local_hours_earlier.
func localHoursEarlier(start time.Time, hours int, loc *time.Location) time.Time {
	for {
		high := start.Add(-time.Microsecond)
		offset := offsetAt(high, loc)
		lastTop := high.Add(-sinceTop(high, loc))
		target := lastTop.Add(-time.Duration(hours-1) * time.Hour)
		var low time.Time
		changed := false
		for high.After(target) {
			low = high.Add(-offsetScanStep)
			if low.Before(target) {
				low = target
			}
			if offsetAt(low, loc) != offset {
				changed = true
				break
			}
			high = low
		}
		if !changed {
			return target
		}
		start = utcOffsetChange(low, high, loc)
		// Skip the hours that started after the offset change, and the change.
		hours -= max(0, -floorHours(start.Sub(lastTop))) + 1
		if hours == 0 {
			return start
		}
	}
}
