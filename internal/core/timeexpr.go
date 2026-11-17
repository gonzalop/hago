package core

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ParseTimeExpression is dt_util.parse_time_expression: "*" or nil for every
// value, "/n" for multiples of n, a single number, or a list of numbers.
func ParseTimeExpression(param any, lo, hi int) ([]int, error) {
	var res []int
	switch p := param.(type) {
	case nil:
		res = rangeInts(lo, hi, 1)
	case string:
		switch {
		case p == "*":
			res = rangeInts(lo, hi, 1)
		case strings.HasPrefix(p, "/"):
			n, err := strconv.Atoi(p[1:])
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("invalid literal for int() with base 10: '%s'", p[1:])
			}
			start := lo + ((-lo%n)+n)%n
			res = rangeInts(start, hi, n)
		default:
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil, fmt.Errorf("invalid literal for int() with base 10: '%s'", p)
			}
			res = []int{n}
		}
	case int:
		res = []int{p}
	case int64:
		res = []int{int(p)}
	case []int:
		res = append([]int(nil), p...)
		sort.Ints(res)
	default:
		return nil, fmt.Errorf("unsupported time expression %v", param)
	}
	for _, v := range res {
		if v < lo || v > hi {
			return nil, fmt.Errorf("Time expression '%v': parameter %d out of range (%d to %d)", param, v, lo, hi)
		}
	}
	return res, nil
}

func rangeInts(from, to, step int) []int {
	var out []int
	for v := from; v <= to; v += step {
		out = append(out, v)
	}
	return out
}

// civil is a wall-clock time in a location plus Python's fold flag, which
// selects the later of two instants during a DST overlap.
type civil struct {
	y                 int
	mo                time.Month
	d, h, mi, s, fold int
}

func civilOf(t time.Time, loc *time.Location) civil {
	t = t.In(loc)
	c := civil{y: t.Year(), mo: t.Month(), d: t.Day(), h: t.Hour(), mi: t.Minute(), s: t.Second()}
	if insts := c.instants(loc); len(insts) == 2 && t.Unix() == insts[1].Unix() {
		c.fold = 1
	}
	return c
}

// add does wall-clock arithmetic (Python aware datetime + timedelta); the
// result has fold 0.
func (c civil) add(d time.Duration) civil {
	t := time.Date(c.y, c.mo, c.d, c.h, c.mi, c.s, 0, time.UTC).Add(d)
	return civil{y: t.Year(), mo: t.Month(), d: t.Day(), h: t.Hour(), mi: t.Minute(), s: t.Second()}
}

// instants returns the instants whose local wall time is c, earliest first:
// none in a DST gap, two in an overlap.
func (c civil) instants(loc *time.Location) []time.Time {
	naive := time.Date(c.y, c.mo, c.d, c.h, c.mi, c.s, 0, time.UTC)
	seen := map[int]bool{}
	var out []time.Time
	for _, probe := range []time.Duration{-36 * time.Hour, 0, 36 * time.Hour} {
		_, off := naive.Add(probe).In(loc).Zone()
		if seen[off] {
			continue
		}
		seen[off] = true
		inst := naive.Add(-time.Duration(off) * time.Second)
		l := inst.In(loc)
		if l.Year() == c.y && l.Month() == c.mo && l.Day() == c.d && l.Hour() == c.h && l.Minute() == c.mi && l.Second() == c.s {
			out = append(out, inst)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func (c civil) exists(loc *time.Location) bool { return len(c.instants(loc)) > 0 }

func (c civil) ambiguous(loc *time.Location) bool { return len(c.instants(loc)) == 2 }

// resolve maps c to an instant using its fold.
func (c civil) resolve(loc *time.Location) time.Time {
	insts := c.instants(loc)
	switch {
	case len(insts) == 0:
		return time.Date(c.y, c.mo, c.d, c.h, c.mi, c.s, 0, loc)
	case c.fold == 1 && len(insts) == 2:
		return insts[1].In(loc)
	}
	return insts[0].In(loc)
}

func lowerBound(arr []int, v int) (int, bool) {
	i := sort.SearchInts(arr, v)
	if i == len(arr) {
		return 0, false
	}
	return arr[i], true
}

// FindNextTimeExpressionTime is dt_util.find_next_time_expression_time: the
// first time at or after now (in loc) whose second, minute and hour are in
// the given sorted lists, with Home Assistant's DST rules: skipped wall
// times move to the next existing match, and a pattern can match twice
// when clocks go back.
func FindNextTimeExpressionTime(now time.Time, loc *time.Location, seconds, minutes, hours []int) (time.Time, error) {
	if len(seconds) == 0 || len(minutes) == 0 || len(hours) == 0 {
		return time.Time{}, fmt.Errorf("Cannot find a next time: Time expression never matches!")
	}
	return findNext(civilOf(now, loc), loc, seconds, minutes, hours), nil
}

func findNext(now civil, loc *time.Location, seconds, minutes, hours []int) time.Time {
	for {
		r := now
		r.fold = 0
		ns, ok := lowerBound(seconds, r.s)
		if !ok {
			ns = seconds[0]
			r = r.add(time.Minute)
		}
		r.s = ns
		nm, ok := lowerBound(minutes, r.mi)
		if !ok || nm != r.mi {
			r.s = seconds[0]
		}
		if !ok {
			nm = minutes[0]
			r = r.add(time.Hour)
		}
		r.mi = nm
		nh, ok := lowerBound(hours, r.h)
		if !ok || nh != r.h {
			r.s, r.mi = seconds[0], minutes[0]
		}
		if !ok {
			nh = hours[0]
			r = r.add(24 * time.Hour)
		}
		r.h = nh

		if loc == time.UTC {
			return r.resolve(loc)
		}
		if !r.exists(loc) {
			now = now.add(time.Second)
			continue
		}
		if !now.ambiguous(loc) {
			return r.resolve(loc)
		}
		if r.ambiguous(loc) {
			r.fold = now.fold
			return r.resolve(loc)
		}
		if now.fold == 0 {
			check := findNext(secondFoldStart(now, loc), loc, seconds, minutes, hours)
			if cc := civilOf(check, loc); cc.ambiguous(loc) {
				cc.fold = 1
				return cc.resolve(loc)
			}
		}
		return r.resolve(loc)
	}
}

// secondFoldStart returns the first wall time of the second fold of an
// ambiguous wall time, by bisecting the transition in UTC.
func secondFoldStart(c civil, loc *time.Location) civil {
	insts := c.instants(loc)
	low, high := insts[0], insts[1]
	_, firstOff := low.In(loc).Zone()
	for gap := high.Sub(low); gap > time.Second; gap = high.Sub(low) {
		mid := low.Add((gap / time.Second / 2) * time.Second)
		if _, off := mid.In(loc).Zone(); off == firstOff {
			low = mid
		} else {
			high = mid
		}
	}
	r := civilOf(high, loc)
	r.fold = 1
	return r
}
