package calendar

import (
	"context"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// Calendar is implemented by any entity embedding *calendar.Entity.
type Calendar interface {
	entity.Entity
	CalendarEntity() *Entity
}

// EventProvider is CalendarEntity.event.
type EventProvider interface {
	Event() *Event
}

// EventsGetter is CalendarEntity.async_get_events.
type EventsGetter interface {
	GetEvents(ctx context.Context, start, end time.Time) ([]Event, error)
}

// EventCreator is CalendarEntity.async_create_event.
type EventCreator interface {
	CreateEvent(ctx context.Context, ev EventInput) error
}

// EventDeleter is CalendarEntity.async_delete_event.
type EventDeleter interface {
	DeleteEvent(ctx context.Context, uid, recurrenceID, recurrenceRange string) error
}

// EventUpdater is CalendarEntity.async_update_event.
type EventUpdater interface {
	UpdateEvent(ctx context.Context, uid string, ev EventInput, recurrenceID, recurrenceRange string) error
}

// EventListener receives pushed event lists (or nil on error) for a WS subscription.
type EventListener func(events *pyval.List)

type eventSubscription struct {
	start    time.Time
	end      time.Time
	listener EventListener
}

// Entity is the base class for calendar entities (CalendarEntity).
type Entity struct {
	entity.Base

	AttrEvent        *Event
	AttrInitialColor *string

	evMu          sync.Mutex
	alarmUnsubs   []func()
	listeners     []*eventSubscription
	debounceTimer *time.Timer
}

// CalendarEntity returns the embedded *Entity.
func (e *Entity) CalendarEntity() *Entity { return e }

// Event implements EventProvider from AttrEvent.
func (e *Entity) Event() *Event { return e.AttrEvent }

func (e *Entity) currentEvent() *Event {
	if p, ok := e.Self().(EventProvider); ok {
		return p.Event()
	}
	return e.AttrEvent
}

func (e *Entity) location() *time.Location {
	if h := e.Hass(); h != nil {
		return h.TimeZone()
	}
	return time.UTC
}

func (e *Entity) now() time.Time {
	if h := e.Hass(); h != nil {
		return h.Now().In(h.TimeZone())
	}
	return time.Now()
}

// UnrecordedAttributes lists description as unrecorded (matches
// _entity_component_unrecorded_attributes = frozenset({DESCRIPTION})).
func (e *Entity) UnrecordedAttributes() []string {
	return []string{AttrDescription}
}

// InitialEntityOptions returns {"calendar": {"color": validated_color}} when
// AttrInitialColor is a valid #rrggbb hex color.
func (e *Entity) InitialEntityOptions() *pyval.Dict {
	if e.AttrInitialColor == nil {
		return nil
	}
	c, err := validateColorHex(*e.AttrInitialColor)
	if err != nil {
		return nil
	}
	return pyval.DictOf(Domain, pyval.DictOf("color", c))
}

// State returns "on" if the next upcoming event is currently active, else "off".
func (e *Entity) State() any {
	ev := e.currentEvent()
	if ev == nil {
		return "off"
	}
	loc := e.location()
	now := e.now()
	start := ev.StartLocal(loc)
	end := ev.EndLocal(loc)
	if !now.Before(start) && now.Before(end) {
		return "on"
	}
	return "off"
}

// StateAttributes returns the calendar entity state attributes.
func (e *Entity) StateAttributes() *pyval.Dict {
	ev := e.currentEvent()
	if ev == nil {
		return nil
	}
	loc := e.location()
	locStr := ""
	if ev.Location != nil {
		locStr = *ev.Location
	}
	descStr := ""
	if ev.Description != nil {
		descStr = *ev.Description
	}
	d := pyval.NewDict()
	_ = d.Set(AttrMessage, ev.Summary)
	_ = d.Set(AttrAllDay, ev.AllDay)
	_ = d.Set(AttrStartTime, ev.StartLocal(loc).Format(dateStrFormat))
	_ = d.Set(AttrEndTime, ev.EndLocal(loc).Format(dateStrFormat))
	_ = d.Set(AttrLocation, locStr)
	_ = d.Set(AttrDescription, descStr)
	return d
}

// BeforeCalculateState reschedules start/end transition alarms and notifies
// websocket event subscribers whenever state is written.
func (e *Entity) BeforeCalculateState() {
	h := e.Hass()
	if h == nil {
		return
	}
	ev := e.currentEvent()
	loc := h.TimeZone()
	now := h.Now().In(loc)

	e.evMu.Lock()
	for _, unsub := range e.alarmUnsubs {
		unsub()
	}
	e.alarmUnsubs = e.alarmUnsubs[:0]

	if ev != nil {
		start := ev.StartLocal(loc)
		end := ev.EndLocal(loc)
		if now.Before(end) {
			update := func(time.Time) {
				entity.WriteState(e.Self())
			}
			if now.Before(start) {
				e.alarmUnsubs = append(e.alarmUnsubs, h.TrackPointInUTCTime(start.UTC(), update))
			}
			e.alarmUnsubs = append(e.alarmUnsubs, h.TrackPointInUTCTime(end.UTC(), update))
		}
	}
	hasListeners := len(e.listeners) > 0
	e.evMu.Unlock()

	if hasListeners {
		e.scheduleListenerUpdate()
	}
}

// WillRemoveFromHass cancels scheduled alarms and debounced listener pushes.
func (e *Entity) WillRemoveFromHass(context.Context) {
	e.evMu.Lock()
	for _, unsub := range e.alarmUnsubs {
		unsub()
	}
	e.alarmUnsubs = nil
	if e.debounceTimer != nil {
		e.debounceTimer.Stop()
		e.debounceTimer = nil
	}
	e.listeners = nil
	e.evMu.Unlock()
}

// GetEvents dispatches to the concrete entity's EventsGetter implementation.
func (e *Entity) GetEvents(ctx context.Context, start, end time.Time) ([]Event, error) {
	if g, ok := e.Self().(EventsGetter); ok {
		return g.GetEvents(ctx, start, end)
	}
	return nil, entity.ErrNotImplemented
}

// SubscribeEvents registers a websocket listener for calendar event updates.
func (e *Entity) SubscribeEvents(start, end time.Time, listener EventListener) func() {
	sub := &eventSubscription{start: start, end: end, listener: listener}
	e.evMu.Lock()
	e.listeners = append(e.listeners, sub)
	e.evMu.Unlock()
	return func() {
		e.evMu.Lock()
		for i, s := range e.listeners {
			if s == sub {
				e.listeners = append(e.listeners[:i], e.listeners[i+1:]...)
				break
			}
		}
		if len(e.listeners) == 0 && e.debounceTimer != nil {
			e.debounceTimer.Stop()
			e.debounceTimer = nil
		}
		e.evMu.Unlock()
	}
}

// PushSingleListener fetches events for [start, end] and pushes them to a single listener.
func (e *Entity) PushSingleListener(start, end time.Time, listener EventListener) {
	go e.fetchAndPush(start, end, []EventListener{listener})
}

func (e *Entity) scheduleListenerUpdate() {
	e.evMu.Lock()
	if e.debounceTimer != nil {
		e.debounceTimer.Stop()
	}
	e.debounceTimer = time.AfterFunc(eventListenerDebounceCooldown, e.updateAllListeners)
	e.evMu.Unlock()
}

type rangeKey struct {
	start int64
	end   int64
}

func (e *Entity) updateAllListeners() {
	e.evMu.Lock()
	subs := append([]*eventSubscription(nil), e.listeners...)
	e.evMu.Unlock()
	if len(subs) == 0 {
		return
	}
	type group struct {
		start     time.Time
		end       time.Time
		listeners []EventListener
	}
	byRange := map[rangeKey]*group{}
	var order []rangeKey
	for _, s := range subs {
		k := rangeKey{start: s.start.UnixNano(), end: s.end.UnixNano()}
		g, ok := byRange[k]
		if !ok {
			g = &group{start: s.start, end: s.end}
			byRange[k] = g
			order = append(order, k)
		}
		g.listeners = append(g.listeners, s.listener)
	}
	for _, k := range order {
		g := byRange[k]
		go e.fetchAndPush(g.start, g.end, g.listeners)
	}
}

func (e *Entity) fetchAndPush(start, end time.Time, listeners []EventListener) {
	events, err := e.GetEvents(context.Background(), start, end)
	if err != nil {
		for _, fn := range listeners {
			fn(nil)
		}
		return
	}
	loc := e.location()
	items := make([]any, len(events))
	for i, ev := range events {
		items[i] = ev.AsDict(loc)
	}
	list := pyval.NewList(items...)
	for _, fn := range listeners {
		fn(list)
	}
}
