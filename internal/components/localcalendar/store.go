package localcalendar

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/pyval"
)

// ErrEventNotFound is returned when an event UID cannot be located for edit/delete.
var ErrEventNotFound = errors.New("unable to find event")

// fileStore persists an ICS file under .storage/local_calendar.<key>.ics.
type fileStore struct {
	mu   sync.Mutex
	path string
}

func newFileStore(configDir, storageKey string) *fileStore {
	return &fileStore{
		path: filepath.Join(configDir, ".storage", fmt.Sprintf("local_calendar.%s.ics", storageKey)),
	}
}

func (s *fileStore) load() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (s *fileStore) save(content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *fileStore) remove() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func newUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	hx := hex.EncodeToString(b[:])
	return hx[0:8] + "-" + hx[8:12] + "-" + hx[12:16] + "-" + hx[16:20] + "-" + hx[20:32]
}

// eventFromInput builds an icsEvent from a calendar.EventInput, storing timed
// events as floating local time (matching HA's local_calendar._parse_event).
func eventFromInput(in calendar.EventInput, loc *time.Location, now time.Time) (*icsEvent, error) {
	if loc == nil {
		loc = time.UTC
	}
	ev := &icsEvent{
		UID:          newUID(),
		DTStamp:      now.UTC(),
		Created:      now.UTC(),
		LastModified: now.UTC(),
		Summary:      in.Summary,
		Description:  in.Description,
		Location:     in.Location,
		HasEnd:       true,
	}
	if in.AllDay {
		ev.Start = icsDate{AllDay: true, Date: in.StartDate}
		ev.End = icsDate{AllDay: true, Date: in.EndDate}
	} else {
		sl := in.Start.In(loc)
		el := in.End.In(loc)
		ev.Start = icsDate{
			Floating: true,
			Time:     time.Date(sl.Year(), sl.Month(), sl.Day(), sl.Hour(), sl.Minute(), sl.Second(), sl.Nanosecond(), time.UTC),
		}
		ev.End = icsDate{
			Floating: true,
			Time:     time.Date(el.Year(), el.Month(), el.Day(), el.Hour(), el.Minute(), el.Second(), el.Nanosecond(), time.UTC),
		}
	}
	if in.RRule != nil && *in.RRule != "" {
		rr, err := parseRRule(*in.RRule)
		if err != nil {
			return nil, err
		}
		// Match HA's local_calendar._parse_event: strip tzinfo from UNTIL
		// after converting to local time so it matches floating dtstart.
		if rr.Until != nil && !rr.Until.AllDay && !rr.Until.Floating {
			ul := rr.Until.Time.In(loc)
			rr.Until = &icsDate{
				Floating: true,
				Time:     time.Date(ul.Year(), ul.Month(), ul.Day(), ul.Hour(), ul.Minute(), ul.Second(), ul.Nanosecond(), time.UTC),
			}
		}
		ev.RRule = rr
	}
	return ev, nil
}

func (cal *icsCalendar) addEvent(ev *icsEvent) {
	if ev.UID == "" {
		ev.UID = newUID()
	}
	cal.Events = append(cal.Events, ev)
}

func (cal *icsCalendar) deleteEvent(uid, recurrenceID, recurrenceRange string, loc *time.Location) error {
	var matching []*icsEvent
	for _, ev := range cal.Events {
		if ev.UID == uid {
			matching = append(matching, ev)
		}
	}
	if len(matching) == 0 {
		return fmt.Errorf("%w: %s", ErrEventNotFound, uid)
	}

	// Non-recurring delete or whole-series delete (no recurrenceID).
	if recurrenceID == "" {
		cal.removeByUID(uid)
		return nil
	}

	// Find parent (no RecurrenceID) and any specific override.
	var parent *icsEvent
	var override *icsEvent
	for _, ev := range matching {
		switch ev.RecurrenceID {
		case "":
			parent = ev
		case recurrenceID:
			override = ev
		}
	}

	recDate, err := parseICSDate(recurrenceID, nil)
	if err != nil {
		return fmt.Errorf("invalid recurrence_id %q: %w", recurrenceID, err)
	}

	if recurrenceRange == rangeThisAndFuture {
		// If deleting from the first occurrence onwards, delete the entire series.
		if parent != nil && parent.Start.recurrenceIDString() == recurrenceID {
			cal.removeByUID(uid)
			return nil
		}
		if parent != nil && parent.RRule != nil {
			parent.RRule = truncateRRuleBefore(parent.RRule, recDate, parent.Start.AllDay, loc)
		}
		// Remove any overrides at or after recurrenceID.
		recLocal := recDate.toLocal(loc)
		var kept []*icsEvent
		for _, ev := range cal.Events {
			if ev.UID == uid && ev.RecurrenceID != "" {
				od, err := parseICSDate(ev.RecurrenceID, nil)
				if err == nil && !od.toLocal(loc).Before(recLocal) {
					continue
				}
			}
			kept = append(kept, ev)
		}
		cal.Events = kept
		return nil
	}

	// Single occurrence delete (Range.NONE):
	if override != nil {
		cal.removeEventPtr(override)
	}
	if parent != nil {
		if parent.RRule == nil {
			cal.removeEventPtr(parent)
			return nil
		}
		parent.ExDates = append(parent.ExDates, recDate)
	}
	return nil
}

func (cal *icsCalendar) editEvent(uid string, newEv *icsEvent, recurrenceID, recurrenceRange string, loc *time.Location) error {
	var parent *icsEvent
	var override *icsEvent
	found := false
	for _, ev := range cal.Events {
		if ev.UID != uid {
			continue
		}
		found = true
		if ev.RecurrenceID == "" {
			parent = ev
		} else if recurrenceID != "" && ev.RecurrenceID == recurrenceID {
			override = ev
		}
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrEventNotFound, uid)
	}

	// Whole event / non-recurring update.
	if recurrenceID == "" || (parent != nil && parent.RRule == nil && override == nil) {
		target := parent
		if target == nil {
			target = override
		}
		newEv.UID = uid
		newEv.Sequence = target.Sequence + 1
		if !target.Created.IsZero() {
			newEv.Created = target.Created
		}
		cal.replaceEventPtr(target, newEv)
		return nil
	}

	recDate, err := parseICSDate(recurrenceID, nil)
	if err != nil {
		return fmt.Errorf("invalid recurrence_id %q: %w", recurrenceID, err)
	}

	if recurrenceRange == rangeThisAndFuture {
		// If editing from the first instance, replace the whole series in place.
		if parent != nil && parent.Start.recurrenceIDString() == recurrenceID {
			newEv.UID = uid
			newEv.Sequence = parent.Sequence + 1
			cal.replaceEventPtr(parent, newEv)
			return nil
		}
		// Truncate parent series before recurrenceID and create a new series.
		if parent != nil && parent.RRule != nil {
			parent.RRule = truncateRRuleBefore(parent.RRule, recDate, parent.Start.AllDay, loc)
		}
		// Remove overrides at or after recurrenceID.
		recLocal := recDate.toLocal(loc)
		var kept []*icsEvent
		for _, ev := range cal.Events {
			if ev.UID == uid && ev.RecurrenceID != "" {
				od, err := parseICSDate(ev.RecurrenceID, nil)
				if err == nil && !od.toLocal(loc).Before(recLocal) {
					continue
				}
			}
			kept = append(kept, ev)
		}
		cal.Events = kept
		newEv.UID = newUID()
		cal.Events = append(cal.Events, newEv)
		return nil
	}

	// Single-instance override (Range.NONE).
	newEv.UID = uid
	newEv.RecurrenceID = recurrenceID
	newEv.RRule = nil
	if override != nil {
		newEv.Sequence = override.Sequence + 1
		cal.replaceEventPtr(override, newEv)
	} else {
		cal.Events = append(cal.Events, newEv)
	}
	return nil
}

func truncateRRuleBefore(rr *rruleSpec, recDate icsDate, allDay bool, _ *time.Location) *rruleSpec {
	cp := rr.clone()
	cp.Count = 0
	if allDay || recDate.AllDay {
		prev := time.Date(recDate.Date.Year, recDate.Date.Month, recDate.Date.Day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
		cp.Until = &icsDate{
			AllDay: true,
			Date:   pyval.Date{Year: prev.Year(), Month: prev.Month(), Day: prev.Day()},
		}
	} else {
		prev := recDate.Time.Add(-time.Second)
		cp.Until = &icsDate{
			Floating: recDate.Floating,
			TZID:     recDate.TZID,
			Time:     prev,
		}
	}
	return cp
}

func (cal *icsCalendar) removeByUID(uid string) {
	var kept []*icsEvent
	for _, ev := range cal.Events {
		if ev.UID != uid {
			kept = append(kept, ev)
		}
	}
	cal.Events = kept
}

func (cal *icsCalendar) removeEventPtr(target *icsEvent) {
	var kept []*icsEvent
	for _, ev := range cal.Events {
		if ev != target {
			kept = append(kept, ev)
		}
	}
	cal.Events = kept
}

func (cal *icsCalendar) replaceEventPtr(target, repl *icsEvent) {
	for i, ev := range cal.Events {
		if ev == target {
			cal.Events[i] = repl
			return
		}
	}
	cal.Events = append(cal.Events, repl)
}
