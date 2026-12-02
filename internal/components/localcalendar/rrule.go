package localcalendar

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	rangeNone          = ""
	rangeThisAndFuture = "THISANDFUTURE"
	maxLookaheadTime   = 365 * 24 * time.Hour
)

type byDayItem struct {
	Ordinal int          // 0 if unspecified, else e.g. 1, 2, -1
	Weekday time.Weekday // 0=Sun .. 6=Sat
}

func (b byDayItem) String() string {
	wd := weekdayToICS(b.Weekday)
	if b.Ordinal == 0 {
		return wd
	}
	return strconv.Itoa(b.Ordinal) + wd
}

type rruleSpec struct {
	Freq       string // DAILY, WEEKLY, MONTHLY, YEARLY
	Interval   int    // >= 1 (default 1)
	Count      int    // 0 if unset
	Until      *icsDate
	ByDay      []byDayItem
	ByMonthDay []int
	ByMonth    []int
	BySetPos   []int
	Wkst       time.Weekday // default Monday
	HasWkst    bool
}

func (r *rruleSpec) clone() *rruleSpec {
	if r == nil {
		return nil
	}
	cp := *r
	if r.Until != nil {
		u := *r.Until
		cp.Until = &u
	}
	cp.ByDay = slices.Clone(r.ByDay)
	cp.ByMonthDay = slices.Clone(r.ByMonthDay)
	cp.ByMonth = slices.Clone(r.ByMonth)
	cp.BySetPos = slices.Clone(r.BySetPos)
	return &cp
}

func (r *rruleSpec) String() string {
	var parts []string
	parts = append(parts, "FREQ="+r.Freq)
	if r.Interval > 1 {
		parts = append(parts, "INTERVAL="+strconv.Itoa(r.Interval))
	}
	if r.Count > 0 {
		parts = append(parts, "COUNT="+strconv.Itoa(r.Count))
	}
	if r.Until != nil {
		parts = append(parts, "UNTIL="+r.Until.recurrenceIDString())
	}
	if len(r.ByMonth) > 0 {
		s := make([]string, len(r.ByMonth))
		for i, m := range r.ByMonth {
			s[i] = strconv.Itoa(m)
		}
		parts = append(parts, "BYMONTH="+strings.Join(s, ","))
	}
	if len(r.ByMonthDay) > 0 {
		s := make([]string, len(r.ByMonthDay))
		for i, md := range r.ByMonthDay {
			s[i] = strconv.Itoa(md)
		}
		parts = append(parts, "BYMONTHDAY="+strings.Join(s, ","))
	}
	if len(r.ByDay) > 0 {
		s := make([]string, len(r.ByDay))
		for i, bd := range r.ByDay {
			s[i] = bd.String()
		}
		parts = append(parts, "BYDAY="+strings.Join(s, ","))
	}
	if len(r.BySetPos) > 0 {
		s := make([]string, len(r.BySetPos))
		for i, sp := range r.BySetPos {
			s[i] = strconv.Itoa(sp)
		}
		parts = append(parts, "BYSETPOS="+strings.Join(s, ","))
	}
	if r.HasWkst {
		parts = append(parts, "WKST="+weekdayToICS(r.Wkst))
	}
	return strings.Join(parts, ";")
}

func parseRRule(s string) (*rruleSpec, error) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "RRULE:"))
	if s == "" {
		return nil, errors.New("empty rrule")
	}
	r := &rruleSpec{Interval: 1, Wkst: time.Monday}
	for part := range strings.SplitSeq(s, ";") {
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("malformed rrule part %q", part)
		}
		switch strings.ToUpper(k) {
		case "FREQ":
			f := strings.ToUpper(v)
			switch f {
			case "DAILY", "WEEKLY", "MONTHLY", "YEARLY":
				r.Freq = f
			default:
				return nil, fmt.Errorf("unsupported FREQ %q", v)
			}
		case "INTERVAL":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("invalid INTERVAL %q", v)
			}
			r.Interval = n
		case "COUNT":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("invalid COUNT %q", v)
			}
			r.Count = n
		case "UNTIL":
			d, err := parseICSDate(v, nil)
			if err != nil {
				return nil, fmt.Errorf("invalid UNTIL %q: %w", v, err)
			}
			r.Until = &d
		case "BYDAY":
			for item := range strings.SplitSeq(v, ",") {
				bd, err := parseByDay(strings.ToUpper(item))
				if err != nil {
					return nil, err
				}
				r.ByDay = append(r.ByDay, bd)
			}
		case "BYMONTHDAY":
			for item := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(item)
				if err != nil || n == 0 || n < -31 || n > 31 {
					return nil, fmt.Errorf("invalid BYMONTHDAY %q", item)
				}
				r.ByMonthDay = append(r.ByMonthDay, n)
			}
		case "BYMONTH":
			for item := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(item)
				if err != nil || n < 1 || n > 12 {
					return nil, fmt.Errorf("invalid BYMONTH %q", item)
				}
				r.ByMonth = append(r.ByMonth, n)
			}
		case "BYSETPOS":
			for item := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(item)
				if err != nil || n == 0 || n < -366 || n > 366 {
					return nil, fmt.Errorf("invalid BYSETPOS %q", item)
				}
				r.BySetPos = append(r.BySetPos, n)
			}
		case "WKST":
			wd, ok := icsToWeekday(strings.ToUpper(v))
			if !ok {
				return nil, fmt.Errorf("invalid WKST %q", v)
			}
			r.Wkst = wd
			r.HasWkst = true
		}
	}
	if r.Freq == "" {
		return nil, errors.New("rrule missing FREQ")
	}
	if r.Count > 0 && r.Until != nil {
		return nil, errors.New("rrule cannot specify both COUNT and UNTIL")
	}
	return r, nil
}

func parseByDay(s string) (byDayItem, error) {
	if len(s) < 2 {
		return byDayItem{}, fmt.Errorf("invalid BYDAY %q", s)
	}
	wdStr := s[len(s)-2:]
	wd, ok := icsToWeekday(wdStr)
	if !ok {
		return byDayItem{}, fmt.Errorf("invalid BYDAY %q", s)
	}
	ord := 0
	if len(s) > 2 {
		n, err := strconv.Atoi(s[:len(s)-2])
		if err != nil || n == 0 {
			return byDayItem{}, fmt.Errorf("invalid BYDAY ordinal %q", s)
		}
		ord = n
	}
	return byDayItem{Ordinal: ord, Weekday: wd}, nil
}

func icsToWeekday(s string) (time.Weekday, bool) {
	switch s {
	case "SU":
		return time.Sunday, true
	case "MO":
		return time.Monday, true
	case "TU":
		return time.Tuesday, true
	case "WE":
		return time.Wednesday, true
	case "TH":
		return time.Thursday, true
	case "FR":
		return time.Friday, true
	case "SA":
		return time.Saturday, true
	default:
		return 0, false
	}
}

func weekdayToICS(w time.Weekday) string {
	switch w {
	case time.Sunday:
		return "SU"
	case time.Monday:
		return "MO"
	case time.Tuesday:
		return "TU"
	case time.Wednesday:
		return "WE"
	case time.Thursday:
		return "TH"
	case time.Friday:
		return "FR"
	case time.Saturday:
		return "SA"
	default:
		return "MO"
	}
}

// expandInstances returns all occurrences of a recurring VEVENT whose interval
// [start, end) overlaps [winStart, winEnd) (in loc), skipping exdates and
// overridden recurrence_ids.
func expandInstances(ev *icsEvent, winStart, winEnd time.Time, loc *time.Location, overrides map[string]bool) []calendar.Event {
	if ev.RRule == nil {
		ce := makeCalendarEvent(ev, ev.Start, ev.End, ev.RecurrenceID, loc)
		if overlaps(ce.StartLocal(loc), ce.EndLocal(loc), winStart, winEnd) {
			return []calendar.Event{ce}
		}
		return nil
	}

	exSet := make(map[string]bool, len(ev.ExDates))
	for _, ex := range ev.ExDates {
		exSet[ex.recurrenceIDString()] = true
	}

	baseStart := ev.Start.toLocal(loc)
	baseEnd := ev.End.toLocal(loc)
	dur := baseEnd.Sub(baseStart)
	daysDur := 0
	if ev.Start.AllDay {
		s := time.Date(ev.Start.Date.Year, ev.Start.Date.Month, ev.Start.Date.Day, 0, 0, 0, 0, time.UTC)
		e := time.Date(ev.End.Date.Year, ev.End.Date.Month, ev.End.Date.Day, 0, 0, 0, 0, time.UTC)
		daysDur = max(int(e.Sub(s)/(24*time.Hour)), 1)
	}

	var untilTime time.Time
	hasUntil := ev.RRule.Until != nil
	if hasUntil {
		if ev.RRule.Until.AllDay {
			untilTime = time.Date(ev.RRule.Until.Date.Year, ev.RRule.Until.Date.Month, ev.RRule.Until.Date.Day, 23, 59, 59, 999999999, loc)
		} else {
			untilTime = ev.RRule.Until.toLocal(loc)
		}
	}

	var out []calendar.Event
	emitted := 0
	const maxIter = 50000

	emit := func(occStart time.Time) (stop bool) {
		if occStart.Before(baseStart) {
			return false
		}
		if hasUntil && occStart.After(untilTime) {
			return true
		}
		if !occStart.Before(winEnd) {
			return true
		}
		emitted++
		if ev.RRule.Count > 0 && emitted > ev.RRule.Count {
			return true
		}

		var sICS, eICS icsDate
		if ev.Start.AllDay {
			sICS = icsDate{AllDay: true, Date: pyval.Date{Year: occStart.Year(), Month: occStart.Month(), Day: occStart.Day()}}
			ed := occStart.AddDate(0, 0, daysDur)
			eICS = icsDate{AllDay: true, Date: pyval.Date{Year: ed.Year(), Month: ed.Month(), Day: ed.Day()}}
		} else {
			occEnd := occStart.Add(dur)
			sICS = icsDate{Floating: ev.Start.Floating, TZID: ev.Start.TZID, Time: occStart}
			if ev.Start.Floating {
				sICS.Time = time.Date(occStart.Year(), occStart.Month(), occStart.Day(), occStart.Hour(), occStart.Minute(), occStart.Second(), occStart.Nanosecond(), time.UTC)
			}
			eICS = icsDate{Floating: ev.End.Floating, TZID: ev.End.TZID, Time: occEnd}
			if ev.End.Floating {
				eICS.Time = time.Date(occEnd.Year(), occEnd.Month(), occEnd.Day(), occEnd.Hour(), occEnd.Minute(), occEnd.Second(), occEnd.Nanosecond(), time.UTC)
			}
		}

		recID := sICS.recurrenceIDString()
		if exSet[recID] || overrides[recID] {
			return false
		}

		ce := makeCalendarEvent(ev, sICS, eICS, recID, loc)
		if overlaps(ce.StartLocal(loc), ce.EndLocal(loc), winStart, winEnd) {
			out = append(out, ce)
		}
		return false
	}

	r := ev.RRule
	interval := max(r.Interval, 1)

	switch r.Freq {
	case "DAILY":
		cur := baseStart
		for range maxIter {
			if matchMonth(cur, r.ByMonth) && matchMonthDay(cur, r.ByMonthDay) && matchWeekday(cur, r.ByDay) {
				if emit(cur) {
					break
				}
			}
			cur = cur.AddDate(0, 0, interval)
			if cur.After(winEnd) && (!hasUntil || cur.After(untilTime)) {
				break
			}
		}

	case "WEEKLY":
		// Align to start of baseStart's week using WKST.
		weekStart := startOfWeek(baseStart, r.Wkst)
		targetDays := r.ByDay
		if len(targetDays) == 0 {
			targetDays = []byDayItem{{Weekday: baseStart.Weekday()}}
		}
		for range maxIter {
			var cands []time.Time
			for d := range 7 {
				day := weekStart.AddDate(0, 0, d)
				if !matchMonth(day, r.ByMonth) {
					continue
				}
				for _, bd := range targetDays {
					if day.Weekday() == bd.Weekday {
						cands = append(cands, day)
						break
					}
				}
			}
			cands = applyBySetPos(cands, r.BySetPos)
			stopped := slices.ContainsFunc(cands, emit)
			if stopped {
				break
			}
			weekStart = weekStart.AddDate(0, 0, 7*interval)
			if weekStart.After(winEnd) {
				break
			}
		}

	case "MONTHLY":
		y, m := baseStart.Year(), int(baseStart.Month())
		for range maxIter {
			cands := monthCandidates(y, time.Month(m), baseStart, r, loc)
			cands = applyBySetPos(cands, r.BySetPos)
			stopped := slices.ContainsFunc(cands, emit)
			if stopped {
				break
			}
			m += interval
			for m > 12 {
				m -= 12
				y++
			}
			firstNext := time.Date(y, time.Month(m), 1, 0, 0, 0, 0, loc)
			if firstNext.After(winEnd) {
				break
			}
		}

	case "YEARLY":
		y := baseStart.Year()
		for range maxIter {
			months := r.ByMonth
			if len(months) == 0 {
				months = []int{int(baseStart.Month())}
			}
			var cands []time.Time
			for _, mo := range months {
				cands = append(cands, monthCandidates(y, time.Month(mo), baseStart, r, loc)...)
			}
			cands = applyBySetPos(cands, r.BySetPos)
			stopped := slices.ContainsFunc(cands, emit)
			if stopped {
				break
			}
			y += interval
			firstNext := time.Date(y, time.January, 1, 0, 0, 0, 0, loc)
			if firstNext.After(winEnd) {
				break
			}
		}
	}

	return out
}

func startOfWeek(t time.Time, wkst time.Weekday) time.Time {
	diff := (int(t.Weekday()) - int(wkst) + 7) % 7
	return t.AddDate(0, 0, -diff)
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func monthCandidates(year int, month time.Month, base time.Time, r *rruleSpec, loc *time.Location) []time.Time {
	if len(r.ByMonth) > 0 && !slices.Contains(r.ByMonth, int(month)) {
		return nil
	}
	dim := daysInMonth(year, month)
	h, mi, sc, ns := base.Hour(), base.Minute(), base.Second(), base.Nanosecond()

	var days []int
	switch {
	case len(r.ByDay) > 0:
		seen := map[int]bool{}
		for _, bd := range r.ByDay {
			var matches []int
			for d := 1; d <= dim; d++ {
				t := time.Date(year, month, d, h, mi, sc, ns, loc)
				if t.Weekday() == bd.Weekday {
					matches = append(matches, d)
				}
			}
			if bd.Ordinal == 0 {
				for _, d := range matches {
					seen[d] = true
				}
			} else if bd.Ordinal > 0 && bd.Ordinal <= len(matches) {
				seen[matches[bd.Ordinal-1]] = true
			} else if bd.Ordinal < 0 && -bd.Ordinal <= len(matches) {
				seen[matches[len(matches)+bd.Ordinal]] = true
			}
		}
		for d := range seen {
			days = append(days, d)
		}
		slices.Sort(days)
	case len(r.ByMonthDay) > 0:
		seen := map[int]bool{}
		for _, md := range r.ByMonthDay {
			d := md
			if d < 0 {
				d = dim + 1 + d
			}
			if d >= 1 && d <= dim {
				seen[d] = true
			}
		}
		for d := range seen {
			days = append(days, d)
		}
		slices.Sort(days)
	default:
		if base.Day() <= dim {
			days = []int{base.Day()}
		}
	}

	if len(r.ByMonthDay) > 0 && len(r.ByDay) > 0 {
		allowed := map[int]bool{}
		for _, md := range r.ByMonthDay {
			d := md
			if d < 0 {
				d = dim + 1 + d
			}
			if d >= 1 && d <= dim {
				allowed[d] = true
			}
		}
		var filtered []int
		for _, d := range days {
			if allowed[d] {
				filtered = append(filtered, d)
			}
		}
		days = filtered
	}

	out := make([]time.Time, len(days))
	for i, d := range days {
		out[i] = time.Date(year, month, d, h, mi, sc, ns, loc)
	}
	return out
}

func applyBySetPos(cands []time.Time, setPos []int) []time.Time {
	if len(setPos) == 0 || len(cands) == 0 {
		return cands
	}
	var out []time.Time
	seen := map[int]bool{}
	for _, sp := range setPos {
		idx := sp - 1
		if sp < 0 {
			idx = len(cands) + sp
		}
		if idx >= 0 && idx < len(cands) && !seen[idx] {
			seen[idx] = true
			out = append(out, cands[idx])
		}
	}
	slices.SortFunc(out, func(a, b time.Time) int {
		if a.Before(b) {
			return -1
		}
		if a.After(b) {
			return 1
		}
		return 0
	})
	return out
}

func matchMonth(t time.Time, byMonth []int) bool {
	return len(byMonth) == 0 || slices.Contains(byMonth, int(t.Month()))
}

func matchMonthDay(t time.Time, byMonthDay []int) bool {
	if len(byMonthDay) == 0 {
		return true
	}
	dim := daysInMonth(t.Year(), t.Month())
	for _, md := range byMonthDay {
		d := md
		if d < 0 {
			d = dim + 1 + d
		}
		if t.Day() == d {
			return true
		}
	}
	return false
}

func matchWeekday(t time.Time, byDay []byDayItem) bool {
	if len(byDay) == 0 {
		return true
	}
	for _, bd := range byDay {
		if t.Weekday() == bd.Weekday {
			return true
		}
	}
	return false
}

func overlaps(evStart, evEnd, winStart, winEnd time.Time) bool {
	return evStart.Before(winEnd) && evEnd.After(winStart)
}

func makeCalendarEvent(ev *icsEvent, sICS, eICS icsDate, recID string, loc *time.Location) calendar.Event {
	ce := calendar.Event{
		Summary:     ev.Summary,
		Description: ev.Description,
		Location:    ev.Location,
		Status:      icsStatusToCalendar(ev.Status),
	}
	if ev.UID != "" {
		uid := ev.UID
		ce.UID = &uid
	}
	if recID != "" {
		rid := recID
		ce.RecurrenceID = &rid
	}
	if ev.RRule != nil {
		rr := ev.RRule.String()
		ce.RRule = &rr
	}
	if sICS.AllDay {
		ce.AllDay = true
		ce.StartDate = sICS.Date
		ce.EndDate = eICS.Date
		s := time.Date(ce.StartDate.Year, ce.StartDate.Month, ce.StartDate.Day, 0, 0, 0, 0, time.UTC)
		e := time.Date(ce.EndDate.Year, ce.EndDate.Month, ce.EndDate.Day, 0, 0, 0, 0, time.UTC)
		if !e.After(s) {
			next := s.AddDate(0, 0, 1)
			ce.EndDate = pyval.Date{Year: next.Year(), Month: next.Month(), Day: next.Day()}
		}
	} else {
		ce.Start = sICS.toLocal(loc)
		ce.End = eICS.toLocal(loc)
		if !ce.End.After(ce.Start) {
			ce.End = ce.Start.Add(30 * time.Minute)
		}
	}
	return ce
}

// overlappingEvents returns all non-cancelled events overlapping [start, end),
// sorted by start time, then end time, then summary.
func (cal *icsCalendar) overlappingEvents(start, end time.Time, loc *time.Location) []calendar.Event {
	// Collect recurrence-id overrides by UID so parent RRULE skips them.
	overridesByUID := map[string]map[string]bool{}
	for _, ev := range cal.Events {
		if ev.RecurrenceID != "" && ev.UID != "" {
			if overridesByUID[ev.UID] == nil {
				overridesByUID[ev.UID] = map[string]bool{}
			}
			overridesByUID[ev.UID][ev.RecurrenceID] = true
		}
	}

	var out []calendar.Event
	for _, ev := range cal.Events {
		if strings.EqualFold(ev.Status, "CANCELLED") {
			continue
		}
		var ov map[string]bool
		if ev.RRule != nil {
			ov = overridesByUID[ev.UID]
		}
		out = append(out, expandInstances(ev, start, end, loc, ov)...)
	}

	slices.SortFunc(out, func(a, b calendar.Event) int {
		as, bs := a.StartLocal(loc), b.StartLocal(loc)
		if as.Before(bs) {
			return -1
		}
		if as.After(bs) {
			return 1
		}
		ae, be := a.EndLocal(loc), b.EndLocal(loc)
		if ae.Before(be) {
			return -1
		}
		if ae.After(be) {
			return 1
		}
		return strings.Compare(a.Summary, b.Summary)
	})
	return out
}
