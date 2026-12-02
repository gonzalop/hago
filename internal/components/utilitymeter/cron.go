package utilitymeter

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// periodToCron converts a named cycle + offset into a 5-field cron pattern,
// matching HA's PERIOD2CRON formatting.
func periodToCron(meterType string, offset time.Duration) string {
	totalSec := int64(offset / time.Second)
	days := int(totalSec / 86400)
	remSec := int(totalSec % 86400)
	hour := remSec / 3600
	minute := (remSec % 3600) / 60
	quarterMinute := (remSec / 60) % 15
	day := days + 1
	weekday := days%7 + 1

	switch meterType {
	case QuarterHourly:
		return fmt.Sprintf("%d/15 * * * *", quarterMinute)
	case Hourly:
		return fmt.Sprintf("%d * * * *", minute)
	case Daily:
		return fmt.Sprintf("%d %d * * *", minute, hour)
	case Weekly:
		return fmt.Sprintf("%d %d * * %d", minute, hour, weekday)
	case Monthly:
		return fmt.Sprintf("%d %d %d * *", minute, hour, day)
	case Bimonthly:
		return fmt.Sprintf("%d %d %d */2 *", minute, hour, day)
	case Quarterly:
		return fmt.Sprintf("%d %d %d */3 *", minute, hour, day)
	case Yearly:
		return fmt.Sprintf("%d %d %d 1/12 *", minute, hour, day)
	default:
		return ""
	}
}

type cronExpr struct {
	minutes uint64 // bits 0..59
	hours   uint32 // bits 0..23
	dom     uint32 // bits 1..31
	months  uint16 // bits 1..12
	dow     uint8  // bits 0..6 (0=Sunday..6=Saturday)
	domWild bool
	dowWild bool
}

var monthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// validateCron checks that a 5-field cron expression is well-formed.
func validateCron(expr string) error {
	_, err := parseCron(expr)
	return err
}

func parseCron(expr string) (*cronExpr, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("invalid cron expression %q: expected 5 fields", expr)
	}
	minBits, _, err := parseCronField(fields[0], 0, 59, nil, false)
	if err != nil {
		return nil, fmt.Errorf("invalid cron minute %q: %w", fields[0], err)
	}
	hourBits, _, err := parseCronField(fields[1], 0, 23, nil, false)
	if err != nil {
		return nil, fmt.Errorf("invalid cron hour %q: %w", fields[1], err)
	}
	domBits, domWild, err := parseCronField(fields[2], 1, 31, nil, false)
	if err != nil {
		return nil, fmt.Errorf("invalid cron day-of-month %q: %w", fields[2], err)
	}
	monBits, _, err := parseCronField(fields[3], 1, 12, monthNames, false)
	if err != nil {
		return nil, fmt.Errorf("invalid cron month %q: %w", fields[3], err)
	}
	dowBits, dowWild, err := parseCronField(fields[4], 0, 7, dowNames, true)
	if err != nil {
		return nil, fmt.Errorf("invalid cron day-of-week %q: %w", fields[4], err)
	}
	// Normalize Sunday=7 to bit 0.
	if dowBits&(1<<7) != 0 {
		dowBits |= 1
		dowBits &^= 1 << 7
	}
	return &cronExpr{
		minutes: minBits,
		hours:   uint32(hourBits),
		dom:     uint32(domBits),
		months:  uint16(monBits),
		dow:     uint8(dowBits),
		domWild: domWild,
		dowWild: dowWild,
	}, nil
}

func parseCronField(field string, minVal, maxVal int, names map[string]int, isDOW bool) (uint64, bool, error) {
	if field == "*" {
		var bits uint64
		for i := minVal; i <= maxVal; i++ {
			bits |= 1 << uint(i)
		}
		return bits, true, nil
	}
	var bits uint64
	wild := false
	for part := range strings.SplitSeq(field, ",") {
		if part == "" {
			return 0, false, fmt.Errorf("empty item")
		}
		step := 1
		base := part
		if before, after, ok := strings.Cut(part, "/"); ok {
			base = before
			stepStr := after
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return 0, false, fmt.Errorf("invalid step %q", stepStr)
			}
			step = n
		}
		var lo, hi int
		if base == "*" {
			lo, hi = minVal, maxVal
			if step == 1 {
				wild = true
			}
		} else if dash := strings.IndexByte(base, '-'); dash >= 0 {
			var err error
			lo, err = parseCronAtom(base[:dash], minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			hi, err = parseCronAtom(base[dash+1:], minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			if lo > hi {
				return 0, false, fmt.Errorf("range %d-%d out of order", lo, hi)
			}
		} else {
			var err error
			lo, err = parseCronAtom(base, minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			if strings.Contains(part, "/") {
				hi = maxVal
				if isDOW && maxVal == 7 && lo == 0 {
					hi = 6
				}
			} else {
				hi = lo
			}
		}
		for v := lo; v <= hi; v += step {
			bits |= 1 << uint(v)
		}
	}
	if bits == 0 {
		return 0, false, fmt.Errorf("matches no values")
	}
	return bits, wild, nil
}

func parseCronAtom(s string, minVal, maxVal int, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToLower(s)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", s)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %d out of range [%d, %d]", v, minVal, maxVal)
	}
	return v, nil
}

func (c *cronExpr) matchDay(t time.Time) bool {
	domMatch := (c.dom & (1 << uint(t.Day()))) != 0
	dowMatch := (c.dow & (1 << uint(t.Weekday()))) != 0
	if !c.domWild && !c.dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// next returns the first time strictly after after that matches c, in after's
// timezone (preserving DST semantics like cronsim).
func (c *cronExpr) next(after time.Time) time.Time {
	loc := after.Location()
	// Start at the next whole minute strictly after after.
	t := time.Date(after.Year(), after.Month(), after.Day(), after.Hour(), after.Minute(), 0, 0, loc)
	if !t.After(after) {
		t = t.Add(time.Minute)
	}
	// Cap search to 8 years (handles Feb 29 leap years).
	limitYear := after.Year() + 8
	for t.Year() <= limitYear {
		if (c.months & (1 << uint(t.Month()))) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.matchDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if (c.hours & (1 << uint(t.Hour()))) == 0 {
			t = t.Add(time.Duration(60-t.Minute()) * time.Minute)
			continue
		}
		if (c.minutes & (1 << uint(t.Minute()))) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}
