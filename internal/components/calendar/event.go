package calendar

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Event is HA's CalendarEvent dataclass.
type Event struct {
	AllDay bool
	// StartDate and EndDate are used when AllDay is true.
	StartDate pyval.Date
	EndDate   pyval.Date
	// Start and End are used when AllDay is false (timezone-aware).
	Start time.Time
	End   time.Time

	Summary      string
	Description  *string
	Location     *string
	UID          *string
	RecurrenceID *string
	RRule        *string
	Status       string
}

// EventInput is a validated event payload from calendar.create_event or
// calendar/event/{create,update}.
type EventInput struct {
	AllDay      bool
	StartDate   pyval.Date
	EndDate     pyval.Date
	Start       time.Time
	End         time.Time
	Summary     string
	Description *string
	Location    *string
	RRule       *string
}

// StartLocal returns the event start as a local time.Time.
func (e Event) StartLocal(loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	if e.AllDay {
		return time.Date(e.StartDate.Year, e.StartDate.Month, e.StartDate.Day, 0, 0, 0, 0, loc)
	}
	return e.Start.In(loc)
}

// EndLocal returns the event end as a local time.Time.
func (e Event) EndLocal(loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	if e.AllDay {
		return time.Date(e.EndDate.Year, e.EndDate.Month, e.EndDate.Day, 0, 0, 0, 0, loc)
	}
	return e.End.In(loc)
}

func formatISO(t time.Time, loc *time.Location) string {
	if loc != nil {
		t = t.In(loc)
	}
	return pyval.FromInstant(t, dtutil.Zone(t.Location())).IsoFormat("T")
}

// AsDict returns CalendarEvent.as_dict() (used for WS subscriptions and triggers).
func (e Event) AsDict(loc *time.Location) *pyval.Dict {
	d := pyval.NewDict()
	if e.AllDay {
		_ = d.Set("start", e.StartDate.PyStr())
		_ = d.Set("end", e.EndDate.PyStr())
	} else {
		_ = d.Set("start", formatISO(e.Start, loc))
		_ = d.Set("end", formatISO(e.End, loc))
	}
	_ = d.Set("summary", e.Summary)
	if e.Description != nil {
		_ = d.Set("description", *e.Description)
	}
	if e.Location != nil {
		_ = d.Set("location", *e.Location)
	}
	if e.UID != nil {
		_ = d.Set("uid", *e.UID)
	}
	if e.RecurrenceID != nil {
		_ = d.Set("recurrence_id", *e.RecurrenceID)
	}
	if e.RRule != nil {
		_ = d.Set("rrule", *e.RRule)
	}
	if e.Status != "" {
		_ = d.Set("status", e.Status)
	}
	_ = d.Set("all_day", e.AllDay)
	return d
}

// AsAPIDict returns dataclasses.asdict(event, dict_factory=api_event_dict_factory)
// used by GET /api/calendars/{entity_id}.
func (e Event) AsAPIDict(loc *time.Location) *pyval.Dict {
	d := pyval.NewDict()
	if e.AllDay {
		_ = d.Set("start", pyval.DictOf("date", e.StartDate.PyStr()))
		_ = d.Set("end", pyval.DictOf("date", e.EndDate.PyStr()))
	} else {
		_ = d.Set("start", pyval.DictOf("dateTime", formatISO(e.Start, loc)))
		_ = d.Set("end", pyval.DictOf("dateTime", formatISO(e.End, loc)))
	}
	_ = d.Set("summary", e.Summary)
	if e.Description != nil {
		_ = d.Set("description", *e.Description)
	} else {
		_ = d.Set("description", nil)
	}
	if e.Location != nil {
		_ = d.Set("location", *e.Location)
	} else {
		_ = d.Set("location", nil)
	}
	if e.UID != nil {
		_ = d.Set("uid", *e.UID)
	} else {
		_ = d.Set("uid", nil)
	}
	if e.RecurrenceID != nil {
		_ = d.Set("recurrence_id", *e.RecurrenceID)
	} else {
		_ = d.Set("recurrence_id", nil)
	}
	if e.RRule != nil {
		_ = d.Set("rrule", *e.RRule)
	} else {
		_ = d.Set("rrule", nil)
	}
	if e.Status != "" {
		_ = d.Set("status", e.Status)
	} else {
		_ = d.Set("status", nil)
	}
	return d
}

// AsServiceDict returns dataclasses.asdict(event, dict_factory=list_events_dict_factory)
// used by calendar.get_events.
func (e Event) AsServiceDict(loc *time.Location) *pyval.Dict {
	d := pyval.NewDict()
	if e.AllDay {
		_ = d.Set("start", e.StartDate.PyStr())
		_ = d.Set("end", e.EndDate.PyStr())
	} else {
		_ = d.Set("start", formatISO(e.Start, loc))
		_ = d.Set("end", formatISO(e.End, loc))
	}
	_ = d.Set("summary", e.Summary)
	if e.Description != nil {
		_ = d.Set("description", *e.Description)
	}
	if e.Location != nil {
		_ = d.Set("location", *e.Location)
	}
	if e.Status != "" {
		_ = d.Set("status", e.Status)
	}
	return d
}

var validRRuleFreqs = map[string]bool{
	"DAILY":   true,
	"WEEKLY":  true,
	"MONTHLY": true,
	"YEARLY":  true,
}

var validWeekdays = map[string]bool{
	"MO": true, "TU": true, "WE": true, "TH": true, "FR": true, "SA": true, "SU": true,
}

var byDayRe = regexp.MustCompile(`^[+-]?([1-9]|[1-4][0-9]|5[0-3])?(MO|TU|WE|TH|FR|SA|SU)$`)

// ValidateRRule validates an RFC 5545 RRULE string as HA's validate_rrule does.
func ValidateRRule(value string) error {
	if value == "" {
		return schema.Errorf("Invalid rrule '': empty")
	}
	raw := strings.TrimPrefix(value, "RRULE:")
	parts := strings.Split(raw, ";")
	seen := make(map[string]string, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" || v == "" {
			return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': malformed part '%s'", value, part))
		}
		ku := strings.ToUpper(k)
		if _, dup := seen[ku]; dup {
			return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': duplicate part '%s'", value, ku))
		}
		seen[ku] = v
		switch ku {
		case "FREQ":
			// checked below
		case "INTERVAL":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid INTERVAL", value))
			}
		case "COUNT":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid COUNT", value))
			}
		case "UNTIL":
			if !isValidRRuleUntil(v) {
				return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid UNTIL '%s'", value, v))
			}
		case "BYDAY":
			for day := range strings.SplitSeq(v, ",") {
				if !byDayRe.MatchString(strings.ToUpper(day)) {
					return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid BYDAY '%s'", value, day))
				}
			}
		case "BYMONTHDAY":
			for md := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(md)
				if err != nil || n == 0 || n < -31 || n > 31 {
					return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid BYMONTHDAY '%s'", value, md))
				}
			}
		case "BYMONTH":
			for m := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(m)
				if err != nil || n < 1 || n > 12 {
					return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid BYMONTH '%s'", value, m))
				}
			}
		case "BYSETPOS":
			for sp := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(sp)
				if err != nil || n == 0 || n < -366 || n > 366 {
					return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid BYSETPOS '%s'", value, sp))
				}
			}
		case "BYYEARDAY":
			for yd := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(yd)
				if err != nil || n == 0 || n < -366 || n > 366 {
					return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid BYYEARDAY '%s'", value, yd))
				}
			}
		case "BYWEEKNO":
			for wn := range strings.SplitSeq(v, ",") {
				n, err := strconv.Atoi(wn)
				if err != nil || n == 0 || n < -53 || n > 53 {
					return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid BYWEEKNO '%s'", value, wn))
				}
			}
		case "WKST":
			if !validWeekdays[strings.ToUpper(v)] {
				return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid WKST '%s'", value, v))
			}
		case "BYHOUR", "BYMINUTE", "BYSECOND":
			for item := range strings.SplitSeq(v, ",") {
				if _, err := strconv.Atoi(item); err != nil {
					return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': invalid %s '%s'", value, ku, item))
				}
			}
		default:
			return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': unknown parameter '%s'", value, ku))
		}
	}
	if _, hasCount := seen["COUNT"]; hasCount {
		if _, hasUntil := seen["UNTIL"]; hasUntil {
			return schema.Errorf(fmt.Sprintf("Invalid rrule '%s': cannot specify both COUNT and UNTIL", value))
		}
	}
	freq, ok := seen["FREQ"]
	if !ok {
		return schema.Errorf("rrule did not contain FREQ")
	}
	if !validRRuleFreqs[strings.ToUpper(freq)] {
		return schema.Errorf(fmt.Sprintf("Invalid frequency for rule: %s", value))
	}
	return nil
}

func isValidRRuleUntil(v string) bool {
	for _, layout := range []string{"20060102T150405Z", "20060102T150405", "20060102"} {
		if _, err := time.Parse(layout, v); err == nil {
			return true
		}
	}
	return false
}

var errInvalidColorHex = errors.New("invalid hex color")

var colorHexRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func validateColorHex(s string) (string, error) {
	if !colorHexRe.MatchString(s) {
		return "", errInvalidColorHex
	}
	return strings.ToLower(s), nil
}
