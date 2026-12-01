package trigger

import (
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type timeT = time.Time

// localDateTime is t as an aware datetime in the instance time zone.
func (e *Env) localDateTime(t time.Time) pyval.DateTime {
	loc := e.Hass.TimeZone()
	return pyval.FromInstant(t, dtutil.Zone(loc))
}

func intAttr(st *core.State, key string) int {
	v, _ := st.Attributes.GetStr(key)
	n, _ := pyval.AsIndex(v)
	return n
}

type entityOffset struct {
	id     string
	offset pyval.TimeDelta
}

// attachTime is the time platform's async_attach_trigger.
func attachTime(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	h := e.Hass
	weekday, hasWeekday := config.GetStr("weekday")
	var mu sync.Mutex
	closed := false
	entities := map[entityOffset]func(){}
	var removes []func()
	cleanup := func() {
		mu.Lock()
		closed = true
		mu.Unlock()
		for _, r := range removes {
			r()
		}
		mu.Lock()
		rs := make([]func(), 0, len(entities))
		for _, r := range entities {
			rs = append(rs, r)
		}
		entities = map[entityOffset]func(){}
		mu.Unlock()
		for _, r := range rs {
			r()
		}
	}
	fire := func(description string, now time.Time, entityID any) {
		local := e.localDateTime(now)
		if hasWeekday {
			current := weekdays[(int(now.In(h.TimeZone()).Weekday())+6)%7]
			if s, ok := weekday.(string); ok {
				if current != s {
					return
				}
			} else if in, _ := pyval.Contains(weekday, current); !in {
				return
			}
		}
		action(info.payload("platform", "time", "now", local, "description", description, "entity_id", entityID), nil)
	}
	// update is update_entity_trigger.
	update := func(entityID string, st *core.State, offset pyval.TimeDelta) {
		key := entityOffset{entityID, offset}
		mu.Lock()
		if remove, ok := entities[key]; ok {
			delete(entities, key)
			mu.Unlock()
			remove()
		} else {
			mu.Unlock()
		}
		if st == nil {
			return
		}
		desc := "time set in " + entityID
		cb := func(now time.Time) { fire(desc, now, entityID) }
		var remove func()
		off := offset.Duration()
		loc := h.TimeZone()
		switch {
		case st.Domain == "input_datetime":
			hasDate := pyval.Truthy(st.Attributes.Value("has_date"))
			hasTime := pyval.Truthy(st.Attributes.Value("has_time"))
			hour, minute, second := 0, 0, 0
			if hasTime {
				hour, minute, second = intAttr(st, "hour"), intAttr(st, "minute"), intAttr(st, "second")
			}
			if hasDate {
				at := time.Date(intAttr(st, "year"), time.Month(intAttr(st, "month")), intAttr(st, "day"),
					hour, minute, second, 0, loc).Add(off)
				if !at.Before(h.Now()) {
					remove = h.TrackPointInUTCTime(at, cb)
				}
			} else if hasTime {
				if off != 0 {
					now := h.Now().In(loc)
					t := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, second, 0, loc).Add(off)
					hour, minute, second = t.Hour(), t.Minute(), t.Second()
				}
				remove, _ = h.TrackTimeChange(int64(hour), int64(minute), int64(second), true, cb)
			}
		case st.Domain == "sensor" && st.State != entity.StateUnavailable && st.State != entity.StateUnknown:
			dc := st.Attributes.Value("device_class")
			if dc != "timestamp" && dc != "uptime" {
				break
			}
			dt, ok := dtutil.ParseDatetime(st.State)
			if !ok {
				break
			}
			at := dt.Instant().Add(off)
			if dt.Naive() {
				w := dt.Wall()
				at = time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), loc).Add(off)
			}
			if at.After(h.Now()) {
				remove = h.TrackPointInUTCTime(at, cb)
			}
		}
		if remove != nil {
			mu.Lock()
			if closed {
				mu.Unlock()
				remove()
				return
			}
			prev := entities[key]
			entities[key] = remove
			mu.Unlock()
			if prev != nil {
				prev()
			}
		}
	}
	type track struct {
		id     string
		offset pyval.TimeDelta
	}
	var toTrack []track
	for _, at := range config.Value("at").(*pyval.List).Items {
		if t, ok := at.(*cv.Template); ok {
			render, err := cv.RenderComplex(t, info.variables(), true)
			if err != nil {
				cleanup()
				return nil, err
			}
			v, err := e.schemasFor(e.v()).timeAtAt(render)
			if err != nil {
				cleanup()
				return nil, &core.HomeAssistantError{Msg: "Limited Template for 'at' rendered a unexpected value '" + pyval.Str(render) +
					"', expected HH:MM, HH:MM:SS or Entity ID with domain 'input_datetime' or 'sensor'"}
			}
			at = v
		}
		switch a := at.(type) {
		case string:
			update(a, h.States.Get(a), pyval.TimeDelta{})
			toTrack = append(toTrack, track{a, pyval.TimeDelta{}})
		case *pyval.Dict:
			id := pyval.Str(a.Value("entity_id"))
			offset, _ := a.Value("offset").(pyval.TimeDelta)
			update(id, h.States.Get(id), offset)
			toTrack = append(toTrack, track{id, offset})
		case pyval.Time:
			remove, err := h.TrackTimeChange(int64(a.Hour), int64(a.Minute), int64(a.Second), true,
				func(now time.Time) { fire("time", now, nil) })
			if err != nil {
				cleanup()
				return nil, err
			}
			removes = append(removes, remove)
		}
	}
	for _, t := range toTrack {
		removes = append(removes, h.TrackStateChangeEvent([]string{t.id}, func(ev *core.Event) {
			update(pyval.Str(ev.Data.Value("entity_id")), stateOf(ev.Data, "new_state"), t.offset)
		}))
	}
	return cleanup, nil
}
