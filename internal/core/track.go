package core

import (
	"math/rand/v2"
	"slices"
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

// keyedTracker is a _KeyedEventTracker: one bus listener dispatching an
// event type to the listeners of its keys, in the order they were added.
// The bus listener goes away with the last listener.
type keyedTracker struct {
	callbacks map[string][]*Listener
	removeBus func()
}

// keyedKind is a _KeyedEventTracker's event type, dispatch keys and filter.
type keyedKind struct {
	name, eventType string
	// keys are the callbacks keys an event dispatches to, in order.
	keys func(d *pyval.Dict) []string
	// filter is false for events no listener wants.
	filter func(d *pyval.Dict, has func(string) bool) bool
}

func eventEntityID(d *pyval.Dict) string {
	id, _ := d.GetStr("entity_id")
	return pyval.Str(id)
}

var (
	// trackStateChange is _KEYED_TRACK_STATE_CHANGE.
	trackStateChange = &keyedKind{name: "track_state_change", eventType: EventStateChanged,
		keys:   func(d *pyval.Dict) []string { return []string{eventEntityID(d)} },
		filter: func(d *pyval.Dict, has func(string) bool) bool { return has(eventEntityID(d)) }}
	// trackStateAddedDomain is _KEYED_TRACK_STATE_ADDED_DOMAIN.
	trackStateAddedDomain = &keyedKind{name: "track_state_added_domain", eventType: EventStateChanged,
		keys: func(d *pyval.Dict) []string {
			domain, _, _ := strings.Cut(eventEntityID(d), ".")
			return []string{domain, MatchAll}
		},
		filter: func(d *pyval.Dict, has func(string) bool) bool {
			if old, _ := d.GetStr("old_state"); old != nil {
				return false
			}
			domain, _, _ := strings.Cut(eventEntityID(d), ".")
			return has(MatchAll) || has(domain)
		}}
)

// trackKeyed is _async_track_event: fn for the events of kind with one
// of keys.
func (h *Hass) trackKeyed(kind *keyedKind, keys []string, fn Listener) (cancel func()) {
	if len(keys) == 0 {
		return func() {}
	}
	h.trackMu.Lock()
	defer h.trackMu.Unlock()
	if h.keyed == nil {
		h.keyed = map[*keyedKind]*keyedTracker{}
	}
	tr := h.keyed[kind]
	if tr == nil {
		tr = &keyedTracker{callbacks: map[string][]*Listener{}}
		h.keyed[kind] = tr
		tr.removeBus, _ = h.Bus.Listen(kind.eventType, func(e *Event) {
			h.trackMu.Lock()
			var targets []*Listener
			for _, k := range kind.keys(e.Data) {
				targets = append(targets, tr.callbacks[k]...)
			}
			h.trackMu.Unlock()
			for _, l := range targets {
				(*l)(e)
			}
		}, func(d *pyval.Dict) bool {
			h.trackMu.Lock()
			defer h.trackMu.Unlock()
			return kind.filter(d, func(k string) bool { return len(tr.callbacks[k]) > 0 })
		})
	}
	job := &fn
	for _, k := range keys {
		tr.callbacks[k] = append(tr.callbacks[k], job)
	}
	return func() {
		h.trackMu.Lock()
		defer h.trackMu.Unlock()
		for _, k := range keys {
			l := tr.callbacks[k]
			if i := slices.Index(l, job); i >= 0 {
				l = slices.Delete(l, i, i+1)
			}
			if len(l) == 0 {
				delete(tr.callbacks, k)
			} else {
				tr.callbacks[k] = l
			}
		}
		if len(tr.callbacks) == 0 && h.keyed[kind] == tr {
			delete(h.keyed, kind)
			tr.removeBus()
		}
	}
}

// TrackStateChangeEvent calls fn for state_changed events of the given
// entity ids, case-insensitive (async_track_state_change_event).
func (h *Hass) TrackStateChangeEvent(entityIDs []string, fn Listener) (cancel func()) {
	ids := make([]string, len(entityIDs))
	for i, e := range entityIDs {
		ids[i] = strings.ToLower(e)
	}
	return h.trackKeyed(trackStateChange, ids, fn)
}

// TrackStateAddedDomain calls fn when an entity of one of domains gets
// its first state (async_track_state_added_domain); MatchAll is every
// domain.
func (h *Hass) TrackStateAddedDomain(domains []string, fn Listener) (cancel func()) {
	ds := make([]string, len(domains))
	for i, d := range domains {
		ds[i] = strings.ToLower(d)
	}
	return h.trackKeyed(trackStateAddedDomain, ds, fn)
}

// TrackDomainStates calls fn for the state_changed events of the entities
// of domains (async_track_state_change_filtered with TrackStates(False,
// set(), domains)): a listener on the entities there are, set up again
// when one is added, before fn sees the addition.
func (h *Hass) TrackDomainStates(domains []string, fn Listener) (cancel func()) {
	var mu sync.Mutex
	var entities func()
	var stopped bool
	setupEntities := func() {
		var ids []string
		for _, d := range domains {
			for _, s := range h.States.All(d) {
				ids = append(ids, s.EntityID)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		if entities != nil {
			entities()
		}
		entities = h.TrackStateChangeEvent(ids, fn)
	}
	added := h.TrackStateAddedDomain(domains, func(e *Event) {
		setupEntities()
		fn(e)
	})
	setupEntities()
	return func() {
		added()
		mu.Lock()
		stopped = true
		e := entities
		entities = nil
		mu.Unlock()
		if e != nil {
			e()
		}
	}
}
