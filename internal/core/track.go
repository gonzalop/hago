package core

import (
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// TrackPointInUTCTime runs fn(at) at the given instant
// (async_track_point_in_utc_time). If the timer fires early according to
// the clock it is re-armed for the remainder, as HA does.
func (h *Hass) TrackPointInUTCTime(at time.Time, fn func(time.Time)) (cancel func()) {
	var mu sync.Mutex
	var stop func() bool
	cancelled := false
	var arm func(d time.Duration)
	arm = func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		if cancelled {
			return
		}
		stop = h.timers().AfterFunc(d, func() {
			if delta := at.Sub(h.Clock.Now()); delta > 0 {
				arm(delta)
				return
			}
			mu.Lock()
			c := cancelled
			mu.Unlock()
			if !c {
				fn(at)
			}
		})
	}
	arm(at.Sub(h.Clock.Now()))
	return func() {
		mu.Lock()
		defer mu.Unlock()
		cancelled = true
		if stop != nil {
			stop()
		}
	}
}

// CallLater runs fn(fireTime) after d (async_call_later).
func (h *Hass) CallLater(d time.Duration, fn func(time.Time)) (cancel func()) {
	return h.TrackPointInUTCTime(h.Clock.Now().Add(d), fn)
}

// TrackTimeInterval runs fn(now) every interval (async_track_time_interval).
func (h *Hass) TrackTimeInterval(interval time.Duration, fn func(time.Time)) (cancel func()) {
	var mu sync.Mutex
	var current func()
	stopped := false
	var schedule func()
	schedule = func() {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		current = h.CallLater(interval, func(time.Time) {
			schedule()
			fn(h.Clock.Now())
		})
	}
	schedule()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		if current != nil {
			current()
		}
	}
}

// TimeZone returns the instance time zone (UTC until core config sets it).
func (h *Hass) TimeZone() *time.Location {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tz == nil {
		return time.UTC
	}
	return h.tz
}

// SetTimeZone sets the instance time zone.
func (h *Hass) SetTimeZone(loc *time.Location) {
	h.mu.Lock()
	h.tz = loc
	h.mu.Unlock()
}

// TrackTimeChange runs fn(now) whenever the time matches the hour, minute
// and second patterns (see ParseTimeExpression), in local time when local
// is true, else UTC (async_track_time_change / async_track_utc_time_change).
// Like HA it fires at a random 50–500 ms offset within the matching second.
func (h *Hass) TrackTimeChange(hour, minute, second any, local bool, fn func(time.Time)) (cancel func(), err error) {
	if hour == nil && minute == nil && second == nil {
		// HA: all None means every second... except that it uses
		// track_time_interval; keep the pattern semantics.
		second = "*"
	}
	secs, err := ParseTimeExpression(second, 0, 59)
	if err != nil {
		return nil, err
	}
	mins, err := ParseTimeExpression(minute, 0, 59)
	if err != nil {
		return nil, err
	}
	hours, err := ParseTimeExpression(hour, 0, 23)
	if err != nil {
		return nil, err
	}
	micro := time.Duration(50_000+rand.IntN(450_001)) * time.Microsecond
	loc := func() *time.Location {
		if local {
			return h.TimeZone()
		}
		return time.UTC
	}
	next := func(from time.Time) time.Time {
		t, _ := FindNextTimeExpressionTime(from, loc(), secs, mins, hours)
		return t.Add(micro)
	}
	var mu sync.Mutex
	var current func()
	stopped := false
	var listener func(time.Time)
	listener = func(time.Time) {
		now := h.Clock.Now()
		mu.Lock()
		if !stopped {
			current = h.TrackPointInUTCTime(next(now.Add(time.Second)), listener)
		}
		mu.Unlock()
		fn(now.In(loc()))
	}
	mu.Lock()
	current = h.TrackPointInUTCTime(next(h.Clock.Now()), listener)
	mu.Unlock()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		current()
	}, nil
}

func (h *Hass) timers() Timers {
	if h.Timers != nil {
		return h.Timers
	}
	return SystemTimers
}

// stateTracker dispatches state_changed events to per-entity listeners
// through one bus listener (async_track_state_change_event).
type stateTracker struct {
	mu        sync.Mutex
	byEntity  map[string]map[uint64]Listener
	nextID    uint64
	removeBus func()
}

// TrackStateChangeEvent calls fn for state_changed events of the given
// entity ids (case-insensitive).
func (h *Hass) TrackStateChangeEvent(entityIDs []string, fn Listener) (cancel func()) {
	if len(entityIDs) == 0 {
		return func() {}
	}
	h.mu.Lock()
	if h.stateTrack == nil {
		h.stateTrack = &stateTracker{byEntity: map[string]map[uint64]Listener{}}
	}
	tr := h.stateTrack
	h.mu.Unlock()

	tr.mu.Lock()
	if tr.removeBus == nil {
		tr.removeBus, _ = h.Bus.Listen(EventStateChanged, func(e *Event) {
			id, _ := e.Data.GetStr("entity_id")
			tr.mu.Lock()
			targets := make([]Listener, 0, len(tr.byEntity[pyval.Str(id)]))
			for _, l := range tr.byEntity[pyval.Str(id)] {
				targets = append(targets, l)
			}
			tr.mu.Unlock()
			for _, l := range targets {
				l(e)
			}
		}, func(d *pyval.Dict) bool {
			id, _ := d.GetStr("entity_id")
			tr.mu.Lock()
			defer tr.mu.Unlock()
			return len(tr.byEntity[pyval.Str(id)]) > 0
		})
	}
	tr.nextID++
	id := tr.nextID
	ids := make([]string, len(entityIDs))
	for i, e := range entityIDs {
		ids[i] = strings.ToLower(e)
		if tr.byEntity[ids[i]] == nil {
			tr.byEntity[ids[i]] = map[uint64]Listener{}
		}
		tr.byEntity[ids[i]][id] = fn
	}
	tr.mu.Unlock()
	return func() {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		for _, e := range ids {
			delete(tr.byEntity[e], id)
			if len(tr.byEntity[e]) == 0 {
				delete(tr.byEntity, e)
			}
		}
	}
}
