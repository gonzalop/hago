// Package localcalendar is the local_calendar integration
// (homeassistant/components/local_calendar): an RFC 5545 iCalendar-backed
// calendar stored in .storage/local_calendar.<key>.ics.
package localcalendar

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/pyval"
)

const prodID = "-//homeassistant.io//local_calendar 1.0//EN"

// ErrParseICS is returned when an ICS stream is malformed.
var ErrParseICS = errors.New("invalid ICS file")

// icsDate represents an RFC 5545 DATE or DATE-TIME value.
// For all-day events, AllDay is true and Date is populated.
// For timed events, AllDay is false:
//   - If Floating is true, Time holds wall-clock components in time.UTC (interpreted in local TZ).
//   - If Floating is false, Time holds the exact instant (in UTC or TZID location).
type icsDate struct {
	AllDay   bool
	Floating bool
	TZID     string
	Date     pyval.Date
	Time     time.Time
}

func (d icsDate) isZero() bool {
	if d.AllDay {
		return d.Date.Year == 0 && d.Date.Month == 0 && d.Date.Day == 0
	}
	return d.Time.IsZero()
}

func (d icsDate) toLocal(loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	if d.AllDay {
		return time.Date(d.Date.Year, d.Date.Month, d.Date.Day, 0, 0, 0, 0, loc)
	}
	if d.Floating {
		return time.Date(d.Time.Year(), d.Time.Month(), d.Time.Day(),
			d.Time.Hour(), d.Time.Minute(), d.Time.Second(), d.Time.Nanosecond(), loc)
	}
	return d.Time.In(loc)
}

func (d icsDate) recurrenceIDString() string {
	if d.AllDay {
		return fmt.Sprintf("%04d%02d%02d", d.Date.Year, int(d.Date.Month), d.Date.Day)
	}
	if d.Floating {
		return d.Time.Format("20060102T150405")
	}
	return d.Time.UTC().Format("20060102T150405Z")
}

func (d icsDate) icsProperty(name string) string {
	if d.AllDay {
		return fmt.Sprintf("%s;VALUE=DATE:%04d%02d%02d", name, d.Date.Year, int(d.Date.Month), d.Date.Day)
	}
	if d.Floating {
		return fmt.Sprintf("%s:%s", name, d.Time.Format("20060102T150405"))
	}
	if d.TZID != "" {
		return fmt.Sprintf("%s;TZID=%s:%s", name, d.TZID, d.Time.Format("20060102T150405"))
	}
	return fmt.Sprintf("%s:%s", name, d.Time.UTC().Format("20060102T150405Z"))
}

// icsEvent is a single VEVENT component in a VCALENDAR.
type icsEvent struct {
	UID          string
	DTStamp      time.Time
	Start        icsDate
	End          icsDate
	HasEnd       bool
	Duration     time.Duration
	HasDuration  bool
	Summary      string
	Description  *string
	Location     *string
	Status       string // "", "CONFIRMED", "TENTATIVE", "CANCELLED"
	RRule        *rruleSpec
	ExDates      []icsDate
	RecurrenceID string
	Sequence     int
	Created      time.Time
	LastModified time.Time
}

// icsCalendar is an in-memory VCALENDAR.
type icsCalendar struct {
	ProdID string
	Events []*icsEvent
}

// parseICS parses an RFC 5545 iCalendar string. An empty string yields an
// empty calendar (matching IcsCalendarStream.calendar_from_ics("")).
func parseICS(content string) (*icsCalendar, error) {
	cal := &icsCalendar{ProdID: prodID}
	if strings.TrimSpace(content) == "" {
		return cal, nil
	}

	lines := unfoldICS(content)
	var stack []string
	var cur *icsEvent
	sawVCal := false

	for _, line := range lines {
		if line == "" {
			continue
		}
		name, params, val, ok := parseContentLine(line)
		if !ok {
			return nil, fmt.Errorf("%w: malformed line %q", ErrParseICS, line)
		}
		switch name {
		case "BEGIN":
			comp := strings.ToUpper(val)
			stack = append(stack, comp)
			switch comp {
			case "VCALENDAR":
				sawVCal = true
			case "VEVENT":
				cur = &icsEvent{}
			}
		case "END":
			comp := strings.ToUpper(val)
			if len(stack) == 0 || stack[len(stack)-1] != comp {
				return nil, fmt.Errorf("%w: mismatched END:%s", ErrParseICS, comp)
			}
			stack = stack[:len(stack)-1]
			if comp == "VEVENT" && cur != nil {
				if cur.Start.isZero() {
					return nil, fmt.Errorf("%w: VEVENT missing DTSTART", ErrParseICS)
				}
				if !cur.HasEnd {
					if cur.HasDuration {
						cur.End = addDurationToICSDate(cur.Start, cur.Duration)
					} else if cur.Start.AllDay {
						next := time.Date(cur.Start.Date.Year, cur.Start.Date.Month, cur.Start.Date.Day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
						cur.End = icsDate{AllDay: true, Date: pyval.Date{Year: next.Year(), Month: next.Month(), Day: next.Day()}}
					} else {
						cur.End = cur.Start
					}
					cur.HasEnd = true
				}
				cal.Events = append(cal.Events, cur)
				cur = nil
			}
		default:
			if len(stack) == 0 {
				continue
			}
			top := stack[len(stack)-1]
			if top == "VCALENDAR" && name == "PRODID" {
				cal.ProdID = val
				continue
			}
			if top != "VEVENT" || cur == nil {
				continue
			}
			if err := applyEventProperty(cur, name, params, val); err != nil {
				return nil, err
			}
		}
	}

	if !sawVCal || len(stack) != 0 {
		return nil, fmt.Errorf("%w: incomplete VCALENDAR", ErrParseICS)
	}
	return cal, nil
}

func applyEventProperty(ev *icsEvent, name string, params map[string]string, val string) error {
	switch name {
	case "UID":
		ev.UID = unescapeICSText(val)
	case "SUMMARY":
		ev.Summary = unescapeICSText(val)
	case "DESCRIPTION":
		s := unescapeICSText(val)
		ev.Description = &s
	case "LOCATION":
		s := unescapeICSText(val)
		ev.Location = &s
	case "STATUS":
		ev.Status = strings.ToUpper(strings.TrimSpace(val))
	case "SEQUENCE":
		if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
			ev.Sequence = n
		}
	case "DTSTAMP":
		if d, err := parseICSDate(val, params); err == nil && !d.AllDay {
			ev.DTStamp = d.Time
		}
	case "CREATED":
		if d, err := parseICSDate(val, params); err == nil && !d.AllDay {
			ev.Created = d.Time
		}
	case "LAST-MODIFIED":
		if d, err := parseICSDate(val, params); err == nil && !d.AllDay {
			ev.LastModified = d.Time
		}
	case "DTSTART":
		d, err := parseICSDate(val, params)
		if err != nil {
			return fmt.Errorf("%w: invalid DTSTART %q: %v", ErrParseICS, val, err)
		}
		ev.Start = d
	case "DTEND":
		d, err := parseICSDate(val, params)
		if err != nil {
			return fmt.Errorf("%w: invalid DTEND %q: %v", ErrParseICS, val, err)
		}
		ev.End = d
		ev.HasEnd = true
	case "DURATION":
		dur, err := parseICSDuration(val)
		if err != nil {
			return fmt.Errorf("%w: invalid DURATION %q: %v", ErrParseICS, val, err)
		}
		ev.Duration = dur
		ev.HasDuration = true
	case "RRULE":
		rr, err := parseRRule(val)
		if err != nil {
			return fmt.Errorf("%w: invalid RRULE %q: %v", ErrParseICS, val, err)
		}
		ev.RRule = rr
	case "EXDATE":
		for part := range strings.SplitSeq(val, ",") {
			d, err := parseICSDate(strings.TrimSpace(part), params)
			if err != nil {
				return fmt.Errorf("%w: invalid EXDATE %q: %v", ErrParseICS, part, err)
			}
			ev.ExDates = append(ev.ExDates, d)
		}
	case "RECURRENCE-ID":
		d, err := parseICSDate(val, params)
		if err != nil {
			return fmt.Errorf("%w: invalid RECURRENCE-ID %q: %v", ErrParseICS, val, err)
		}
		ev.RecurrenceID = d.recurrenceIDString()
	}
	return nil
}

// serializeICS renders an icsCalendar to RFC 5545 text with CRLF line endings.
func serializeICS(cal *icsCalendar) string {
	var b strings.Builder
	writeLine := func(s string) {
		b.WriteString(foldICSLine(s))
		b.WriteString("\r\n")
	}

	writeLine("BEGIN:VCALENDAR")
	pid := cal.ProdID
	if pid == "" {
		pid = prodID
	}
	writeLine("PRODID:" + pid)
	writeLine("VERSION:2.0")

	for _, ev := range cal.Events {
		writeLine("BEGIN:VEVENT")
		if !ev.DTStamp.IsZero() {
			writeLine("DTSTAMP:" + ev.DTStamp.UTC().Format("20060102T150405Z"))
		}
		if ev.UID != "" {
			writeLine("UID:" + escapeICSText(ev.UID))
		}
		writeLine(ev.Start.icsProperty("DTSTART"))
		if ev.HasEnd && !ev.End.isZero() {
			writeLine(ev.End.icsProperty("DTEND"))
		}
		writeLine("SUMMARY:" + escapeICSText(ev.Summary))
		if ev.Description != nil {
			writeLine("DESCRIPTION:" + escapeICSText(*ev.Description))
		}
		if ev.Location != nil {
			writeLine("LOCATION:" + escapeICSText(*ev.Location))
		}
		if ev.Status != "" {
			writeLine("STATUS:" + ev.Status)
		}
		if ev.RRule != nil {
			writeLine("RRULE:" + ev.RRule.String())
		}
		for _, ex := range ev.ExDates {
			writeLine(ex.icsProperty("EXDATE"))
		}
		if ev.RecurrenceID != "" {
			if len(ev.RecurrenceID) == 8 {
				writeLine("RECURRENCE-ID;VALUE=DATE:" + ev.RecurrenceID)
			} else {
				writeLine("RECURRENCE-ID:" + ev.RecurrenceID)
			}
		}
		if !ev.Created.IsZero() {
			writeLine("CREATED:" + ev.Created.UTC().Format("20060102T150405Z"))
		}
		if !ev.LastModified.IsZero() {
			writeLine("LAST-MODIFIED:" + ev.LastModified.UTC().Format("20060102T150405Z"))
		}
		if ev.Sequence != 0 {
			writeLine("SEQUENCE:" + strconv.Itoa(ev.Sequence))
		}
		writeLine("END:VEVENT")
	}

	writeLine("END:VCALENDAR")
	return b.String()
}

func unfoldICS(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	raw := strings.Split(s, "\n")
	var out []string
	for _, line := range raw {
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			if len(out) > 0 {
				out[len(out)-1] += line[1:]
				continue
			}
		}
		out = append(out, line)
	}
	return out
}

func foldICSLine(line string) string {
	const limit = 75
	if len(line) <= limit {
		return line
	}
	var b strings.Builder
	b.Grow(len(line) + len(line)/limit*3)
	col := 0
	for _, r := range line {
		rw := len(string(r))
		if col+rw > limit {
			b.WriteString("\r\n ")
			col = 1
		}
		b.WriteRune(r)
		col += rw
	}
	return b.String()
}

func parseContentLine(line string) (name string, params map[string]string, value string, ok bool) {
	// Find first unquoted ':'.
	inQuote := false
	colon := -1
	for i := 0; i < len(line); i++ {
		if line[i] == '"' {
			inQuote = !inQuote
		} else if line[i] == ':' && !inQuote {
			colon = i
			break
		}
	}
	if colon <= 0 {
		return "", nil, "", false
	}
	left := line[:colon]
	value = line[colon+1:]

	parts := splitUnquoted(left, ';')
	name = strings.ToUpper(strings.TrimSpace(parts[0]))
	if name == "" {
		return "", nil, "", false
	}
	if len(parts) > 1 {
		params = make(map[string]string, len(parts)-1)
		for _, p := range parts[1:] {
			k, v, hasEq := strings.Cut(p, "=")
			if !hasEq {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"`)
			params[strings.ToUpper(strings.TrimSpace(k))] = v
		}
	}
	return name, params, value, true
}

func splitUnquoted(s string, sep byte) []string {
	var out []string
	inQuote := false
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			inQuote = !inQuote
		} else if s[i] == sep && !inQuote {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

func escapeICSText(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\r\n", `\n`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, ";", `\;`)
	s = strings.ReplaceAll(s, ",", `\,`)
	return s
}

func unescapeICSText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n', 'N':
				b.WriteByte('\n')
			case '\\', ';', ',':
				b.WriteByte(s[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func parseICSDate(val string, params map[string]string) (icsDate, error) {
	val = strings.TrimSpace(val)
	valType := ""
	tzid := ""
	if params != nil {
		valType = strings.ToUpper(params["VALUE"])
		tzid = params["TZID"]
	}
	if valType == "DATE" || (len(val) == 8 && !strings.Contains(val, "T")) {
		t, err := time.Parse("20060102", val)
		if err != nil {
			return icsDate{}, err
		}
		return icsDate{
			AllDay: true,
			Date:   pyval.Date{Year: t.Year(), Month: t.Month(), Day: t.Day()},
		}, nil
	}
	if strings.HasSuffix(val, "Z") {
		t, err := time.Parse("20060102T150405Z", val)
		if err != nil {
			return icsDate{}, err
		}
		return icsDate{Time: t.UTC()}, nil
	}
	if tzid != "" {
		loc, err := time.LoadLocation(tzid)
		if err != nil {
			// Fall back to floating if unknown TZID.
			t, err2 := time.Parse("20060102T150405", val)
			if err2 != nil {
				return icsDate{}, err2
			}
			return icsDate{Floating: true, Time: t}, nil
		}
		t, err := time.ParseInLocation("20060102T150405", val, loc)
		if err != nil {
			return icsDate{}, err
		}
		return icsDate{TZID: tzid, Time: t}, nil
	}
	t, err := time.Parse("20060102T150405", val)
	if err != nil {
		return icsDate{}, err
	}
	return icsDate{Floating: true, Time: t}, nil
}

func parseICSDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty duration")
	}
	sign := time.Duration(1)
	switch s[0] {
	case '-':
		sign = -1
		s = s[1:]
	case '+':
		s = s[1:]
	}
	if !strings.HasPrefix(s, "P") {
		return 0, fmt.Errorf("missing P prefix: %q", s)
	}
	s = s[1:]
	var total time.Duration
	inTime := false
	num := 0
	hasNum := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 'T' {
			inTime = true
			continue
		}
		if c >= '0' && c <= '9' {
			num = num*10 + int(c-'0')
			hasNum = true
			continue
		}
		if !hasNum {
			return 0, fmt.Errorf("unexpected unit %c", c)
		}
		switch c {
		case 'W':
			total += time.Duration(num) * 7 * 24 * time.Hour
		case 'D':
			total += time.Duration(num) * 24 * time.Hour
		case 'H':
			if !inTime {
				return 0, errors.New("H outside time part")
			}
			total += time.Duration(num) * time.Hour
		case 'M':
			if !inTime {
				return 0, errors.New("M outside time part")
			}
			total += time.Duration(num) * time.Minute
		case 'S':
			if !inTime {
				return 0, errors.New("S outside time part")
			}
			total += time.Duration(num) * time.Second
		default:
			return 0, fmt.Errorf("unknown duration unit %c", c)
		}
		num = 0
		hasNum = false
	}
	return sign * total, nil
}

func addDurationToICSDate(d icsDate, dur time.Duration) icsDate {
	if d.AllDay {
		days := max(int(dur/(24*time.Hour)), 1)
		t := time.Date(d.Date.Year, d.Date.Month, d.Date.Day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, days)
		return icsDate{AllDay: true, Date: pyval.Date{Year: t.Year(), Month: t.Month(), Day: t.Day()}}
	}
	out := d
	out.Time = d.Time.Add(dur)
	return out
}

func icsStatusToCalendar(status string) string {
	switch strings.ToUpper(status) {
	case "CONFIRMED":
		return calendar.StatusConfirmed
	case "TENTATIVE":
		return calendar.StatusTentative
	default:
		return ""
	}
}
