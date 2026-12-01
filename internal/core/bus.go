package core

import (
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// Listener receives events. It runs on the dispatching goroutine and must
// not block.
type Listener func(*Event)

// EventFilter decides from the event data whether a listener runs.
type EventFilter func(data *pyval.Dict) bool

type listener struct {
	fn     Listener
	filter EventFilter
	once   *atomic.Bool // non-nil for listen-once
	id     uint64
}

type queued struct {
	typ     string
	data    *pyval.Dict
	origin  EventOrigin
	context *Context
	at      time.Time // time_fired; zero: at dispatch
}

// maxQueuedDispatches is _MAX_QUEUED_EVENT_DISPATCHES.
const maxQueuedDispatches = 10_000

// Bus is the event bus.
type Bus struct {
	clock Clock
	log   *slog.Logger

	mu          sync.Mutex // guards listeners, queue, dispatching
	listeners   map[string][]*listener
	nextID      uint64
	queue       []queued
	dispatching bool
	queuedCount int
}

// NewBus returns an empty bus.
func NewBus(clock Clock, log *slog.Logger) *Bus {
	if clock == nil {
		clock = SystemClock
	}
	if log == nil {
		log = slog.Default()
	}
	return &Bus{clock: clock, log: log, listeners: map[string][]*listener{}}
}

// ErrEventLoop is returned when listeners queue too many events while one
// event is dispatched.
type ErrEventLoop struct{ Type string }

func (e *ErrEventLoop) Error() string {
	return fmt.Sprintf("Event %s not fired: more than %d events were queued by event listeners while dispatching a single event; event listeners are likely firing events in an endless loop", e.Type, maxQueuedDispatches)
}

// Fire fires an event. If no dispatch is in progress the calling goroutine
// dispatches it (and anything queued meanwhile) before returning;
// otherwise the event is queued and delivered by the active dispatcher.
func (b *Bus) Fire(typ string, data *pyval.Dict, origin EventOrigin, ctx *Context) error {
	if len(typ) > MaxLengthEventType {
		return &MaxLengthExceeded{Value: typ, Property: "event_type", Max: MaxLengthEventType}
	}
	if origin == "" {
		origin = OriginLocal
	}
	if data == nil {
		data = pyval.NewDict()
	}
	b.mu.Lock()
	tooMany := b.dispatching && b.queuedCount >= maxQueuedDispatches
	b.mu.Unlock()
	if tooMany {
		return &ErrEventLoop{typ}
	}
	b.enqueue(typ, data, origin, ctx)
	b.drain()
	return nil
}

// FireAt is Fire with the event's time_fired (async_fire's time_fired).
func (b *Bus) FireAt(typ string, data *pyval.Dict, origin EventOrigin, ctx *Context, at time.Time) error {
	if len(typ) > MaxLengthEventType {
		return &MaxLengthExceeded{Value: typ, Property: "event_type", Max: MaxLengthEventType}
	}
	if origin == "" {
		origin = OriginLocal
	}
	if data == nil {
		data = pyval.NewDict()
	}
	b.enqueueAt(typ, data, origin, ctx, at)
	b.drain()
	return nil
}

// enqueue appends an event to the queue. Callers that need their event
// ordered with other state (the state machine) call it under their own
// lock, then call drain after releasing it.
func (b *Bus) enqueue(typ string, data *pyval.Dict, origin EventOrigin, ctx *Context) {
	b.enqueueAt(typ, data, origin, ctx, time.Time{})
}

// enqueueAt is enqueue with the event's time_fired.
func (b *Bus) enqueueAt(typ string, data *pyval.Dict, origin EventOrigin, ctx *Context, at time.Time) {
	b.mu.Lock()
	b.queue = append(b.queue, queued{typ, data, origin, ctx, at})
	if b.dispatching {
		b.queuedCount++
	}
	b.mu.Unlock()
}

// drain dispatches queued events unless another goroutine already is.
func (b *Bus) drain() {
	b.mu.Lock()
	if b.dispatching {
		b.mu.Unlock()
		return
	}
	b.dispatching = true
	b.queuedCount = 0
	for len(b.queue) > 0 {
		q := b.queue[0]
		b.queue = b.queue[1:]
		targets := b.targets(q.typ)
		b.mu.Unlock()
		b.dispatch(q, targets)
		b.mu.Lock()
	}
	b.queue = nil
	b.dispatching = false
	b.mu.Unlock()
}

// targets returns a snapshot of the listeners for typ followed by the
// match-all listeners. Must hold b.mu.
func (b *Bus) targets(typ string) []*listener {
	specific := b.listeners[typ]
	var all []*listener
	if typ != MatchAll && !eventsExcludedFromMatchAll[typ] {
		all = b.listeners[MatchAll]
	}
	out := make([]*listener, 0, len(specific)+len(all))
	out = append(out, specific...)
	return append(out, all...)
}

func (b *Bus) dispatch(q queued, targets []*listener) {
	var ev *Event
	for _, l := range targets {
		if l.filter != nil && !b.runFilter(l, q.data) {
			continue
		}
		if l.once != nil && !l.once.CompareAndSwap(false, true) {
			continue
		}
		if ev == nil {
			now := q.at
			if now.IsZero() {
				now = b.clock.Now()
			}
			ctx := q.context
			if ctx == nil {
				ctx = contextAt(now)
			}
			ev = &Event{Type: q.typ, Data: q.data, Origin: q.origin, TimeFired: now, Context: ctx}
			ctx.origin.CompareAndSwap(nil, ev)
		}
		b.runListener(l, ev)
	}
}

func (b *Bus) runFilter(l *listener, data *pyval.Dict) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			b.log.Error("Error in event filter", "panic", r)
			ok = false
		}
	}()
	return l.filter(data)
}

func (b *Bus) runListener(l *listener, ev *Event) {
	defer func() {
		if r := recover(); r != nil {
			b.log.Error("Error running listener", "event", ev.Type, "panic", r)
		}
	}()
	l.fn(ev)
}

// Listen registers fn for events of typ (or MatchAll). The returned function
// removes the listener. state_reported listeners require a filter, as in HA.
func (b *Bus) Listen(typ string, fn Listener, filter EventFilter) (remove func(), err error) {
	if typ == EventStateReported && filter == nil {
		return nil, fmt.Errorf("Event filter is required for event %s", typ)
	}
	return b.add(typ, &listener{fn: fn, filter: filter}), nil
}

// ListenOnce registers fn to run for the next matching event only.
func (b *Bus) ListenOnce(typ string, fn Listener) (remove func()) {
	return b.add(typ, &listener{fn: fn, once: new(atomic.Bool)})
}

func (b *Bus) add(typ string, l *listener) func() {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	l.id = id
	var removed atomic.Bool
	removeFn := func() {
		if removed.Swap(true) {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		ls := b.listeners[typ]
		for i, x := range ls {
			if x.id == id {
				// Copy so snapshots taken by an ongoing dispatch stay valid.
				nl := make([]*listener, 0, len(ls)-1)
				nl = append(nl, ls[:i]...)
				b.listeners[typ] = append(nl, ls[i+1:]...)
				break
			}
		}
		if len(b.listeners[typ]) == 0 && typ != MatchAll {
			delete(b.listeners, typ)
		}
	}
	if l.once != nil {
		orig := l.fn
		l.fn = func(e *Event) {
			removeFn()
			orig(e)
		}
	}
	b.listeners[typ] = append(b.listeners[typ], l)
	b.mu.Unlock()
	return removeFn
}

// ListenerCounts returns the number of listeners per event type.
func (b *Bus) ListenerCounts() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]int, len(b.listeners))
	for k, v := range b.listeners {
		out[k] = len(v)
	}
	return out
}
