package calendar

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	triggerEventStart     = "start"
	triggerEventEnd       = "end"
	triggerUpdateInterval = 15 * time.Minute
	confOffsetType        = "offset_type"
	offsetTypeBefore      = "before"
	offsetTypeAfter       = "after"
)

// RegisterTrigger registers the calendar automation triggers
// ("calendar", "calendar.event_started", "calendar.event_ended") on env.
func RegisterTrigger(env *trigger.Env, m *entity.Manager) {
	if env == nil || m == nil {
		return
	}
	env.Register(Domain, &trigger.Platform{
		Schema: singleEntityTriggerSchema,
		Attach: func(e *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			return attachSingleEntityTrigger(e, m, config, action, info)
		},
	})
	env.Register(Domain+".event_started", &trigger.Platform{
		NewStyle: true,
		Schema:   targetEventTriggerSchema(Domain + ".event_started"),
		Attach: func(e *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			return attachTargetEventTrigger(e, m, triggerEventStart, config, action, info)
		},
	})
	env.Register(Domain+".event_ended", &trigger.Platform{
		NewStyle: true,
		Schema:   targetEventTriggerSchema(Domain + ".event_ended"),
		Attach: func(e *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			return attachTargetEventTrigger(e, m, triggerEventEnd, config, action, info)
		},
	})
}

func singleEntityTriggerSchema(v *cv.V) schema.Validator {
	return trigger.Extend(v,
		schema.F(schema.Required("platform"), schema.Literal(Domain)),
		schema.F(schema.Required("entity_id"), entity.IDValidator),
		schema.F(schema.Default("event", triggerEventStart), schema.In(triggerEventStart, triggerEventEnd)),
		schema.F(schema.Default("offset", pyval.TimeDelta{}), schema.TimePeriod),
	)
}

func targetEventTriggerSchema(plat string) func(*cv.V) schema.Validator {
	return func(v *cv.V) schema.Validator {
		optDict := schema.NewDict(schema.PreventExtra,
			schema.F(schema.Default("offset", pyval.TimeDelta{}), schema.TimePeriod),
			schema.F(schema.Optional(confOffsetType), schema.In(offsetTypeBefore, offsetTypeAfter)),
		)
		optionsVal := func(val any) (any, error) {
			out, err := optDict.Validate(val)
			if err != nil {
				return nil, err
			}
			d := out.(*pyval.Dict)
			if ot, ok := d.StrOK(confOffsetType); ok {
				d.Delete(confOffsetType)
				if ot == offsetTypeBefore {
					if td, ok := d.Value("offset").(pyval.TimeDelta); ok {
						_ = d.Set("offset", pyval.TimeDelta{
							Days:         -td.Days,
							Seconds:      -td.Seconds,
							Microseconds: -td.Microseconds,
						})
					}
				}
			}
			return d, nil
		}
		targetDict := schema.NewDict(schema.PreventExtra,
			schema.F(schema.Optional("entity_id"), entity.EntityIDs),
			schema.F(schema.Optional("device_id"), schema.All(schema.EnsureList, schema.ListOf(schema.Str))),
			schema.F(schema.Optional("area_id"), schema.All(schema.EnsureList, schema.ListOf(schema.Str))),
			schema.F(schema.Optional("floor_id"), schema.All(schema.EnsureList, schema.ListOf(schema.Str))),
			schema.F(schema.Optional("label_id"), schema.All(schema.EnsureList, schema.ListOf(schema.Str))),
		)
		return trigger.Extend(v,
			schema.F(schema.Required("platform"), schema.Literal(plat)),
			schema.F(schema.Default("options", pyval.NewDict()), optionsVal),
			schema.F(schema.Required("target"), targetDict.Validate),
		)
	}
}

func getCalendarEntity(m *entity.Manager, eid string) (Calendar, error) {
	c := m.Component(Domain)
	if c == nil {
		return nil, &core.HomeAssistantError{Msg: "Entity does not exist " + eid + " or is not a calendar entity"}
	}
	e := c.Entity(eid)
	cal, ok := e.(Calendar)
	if !ok {
		return nil, &core.HomeAssistantError{Msg: "Entity does not exist " + eid + " or is not a calendar entity"}
	}
	return cal, nil
}

func attachSingleEntityTrigger(env *trigger.Env, m *entity.Manager, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	eid, _ := config.StrOK("entity_id")
	eventType, _ := config.StrOK("event")
	offsetTD, _ := config.Value("offset").(pyval.TimeDelta)
	offset := offsetTD.Duration()

	if _, err := getCalendarEntity(m, eid); err != nil {
		return nil, err
	}

	l := newCalendarEventListener(env.Hass, m, []string{eid}, eventType, offset, offsetTD, action, info)
	l.start()
	return l.stop, nil
}

func attachTargetEventTrigger(env *trigger.Env, m *entity.Manager, eventType string, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	opts, _ := config.DictOK("options")
	offsetTD, _ := opts.Value("offset").(pyval.TimeDelta)
	offset := offsetTD.Duration()

	target, _ := config.DictOK("target")
	var eids []string
	if target != nil {
		if v, ok := target.GetStr("entity_id"); ok {
			if list, ok := v.(*pyval.List); ok {
				for _, item := range list.Items {
					if s, ok := item.(string); ok && strings.HasPrefix(s, Domain+".") {
						eids = append(eids, s)
					}
				}
			}
		}
	}
	if len(eids) == 0 {
		// shortcut: calendar.event_started/event_ended target resolves explicit
		// entity_ids; dynamic area/device/floor/label target tracking is deferred.
		return nil, &core.HomeAssistantError{Msg: "No calendar target entity_id defined"}
	}
	l := newCalendarEventListener(env.Hass, m, eids, eventType, offset, offsetTD, action, info)
	l.start()
	return l.stop, nil
}

type queuedCalendarEvent struct {
	triggerTime time.Time // UTC
	event       Event
	entityID    string
}

type timespan struct {
	start time.Time // local
	end   time.Time // local (exclusive)
}

func newTimespan(start time.Time, dur time.Duration) timespan {
	return timespan{
		start: start,
		end:   start.UTC().Add(dur).In(start.Location()),
	}
}

func (ts timespan) withOffset(off time.Duration) timespan {
	loc := ts.start.Location()
	return timespan{
		start: ts.start.UTC().Add(off).In(loc),
		end:   ts.end.UTC().Add(off).In(loc),
	}
}

func (ts timespan) contains(t time.Time) bool {
	u := t.UTC()
	return !u.Before(ts.start.UTC()) && u.Before(ts.end.UTC())
}

func (ts timespan) nextUpcoming(now time.Time, interval time.Duration) timespan {
	loc := ts.start.Location()
	base := ts.end.UTC()
	if now.UTC().After(base) {
		base = now.UTC()
	}
	return timespan{
		start: ts.end,
		end:   base.Add(interval).In(loc),
	}
}

type calendarEventListener struct {
	hass      *core.Hass
	mgr       *entity.Manager
	entityIDs []string
	eventType string
	offset    time.Duration
	offsetTD  pyval.TimeDelta
	action    trigger.Action
	info      *trigger.Info

	mu           sync.Mutex
	stopped      bool
	span         timespan
	events       []queuedCalendarEvent
	unsubEvent   func()
	unsubRefresh func()
}

func newCalendarEventListener(h *core.Hass, m *entity.Manager, eids []string, eventType string, offset time.Duration, offsetTD pyval.TimeDelta, action trigger.Action, info *trigger.Info) *calendarEventListener {
	loc := h.TimeZone()
	return &calendarEventListener{
		hass:      h,
		mgr:       m,
		entityIDs: eids,
		eventType: eventType,
		offset:    offset,
		offsetTD:  offsetTD,
		action:    action,
		info:      info,
		span:      newTimespan(h.Now().In(loc), triggerUpdateInterval),
	}
}

func (l *calendarEventListener) start() {
	l.mu.Lock()
	span := l.span
	l.mu.Unlock()

	fetched := l.fetchQueued(span)

	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.events = append(l.events, fetched...)
	l.unsubRefresh = l.hass.TrackTimeInterval(triggerUpdateInterval, func(now time.Time) {
		l.handleRefresh(now)
	})
	l.scheduleNextLocked()
	l.mu.Unlock()
}

func (l *calendarEventListener) stop() {
	l.mu.Lock()
	l.stopped = true
	if l.unsubEvent != nil {
		l.unsubEvent()
		l.unsubEvent = nil
	}
	if l.unsubRefresh != nil {
		l.unsubRefresh()
		l.unsubRefresh = nil
	}
	l.mu.Unlock()
}

func (l *calendarEventListener) fetchQueued(span timespan) []queuedCalendarEvent {
	offsetSpan := span.withOffset(-l.offset)
	queryEnd := offsetSpan.end.UTC().Add(time.Second).In(offsetSpan.end.Location())
	loc := l.hass.TimeZone()

	var results []queuedCalendarEvent
	for _, eid := range l.entityIDs {
		cal, err := getCalendarEntity(l.mgr, eid)
		if err != nil {
			continue
		}
		evs, err := cal.CalendarEntity().GetEvents(context.Background(), offsetSpan.start, queryEnd)
		if err != nil {
			continue
		}
		for _, ev := range evs {
			var trigTime time.Time
			if l.eventType == triggerEventStart {
				trigTime = ev.StartLocal(loc)
			} else {
				trigTime = ev.EndLocal(loc)
			}
			if !offsetSpan.contains(trigTime) {
				continue
			}
			results = append(results, queuedCalendarEvent{
				triggerTime: trigTime.UTC().Add(l.offset),
				event:       ev,
				entityID:    eid,
			})
		}
	}
	slices.SortFunc(results, func(a, b queuedCalendarEvent) int {
		if a.triggerTime.Before(b.triggerTime) {
			return -1
		}
		if a.triggerTime.After(b.triggerTime) {
			return 1
		}
		return 0
	})
	return results
}

func (l *calendarEventListener) scheduleNextLocked() {
	if l.stopped || len(l.events) == 0 {
		return
	}
	at := l.events[0].triggerTime
	l.unsubEvent = l.hass.TrackPointInUTCTime(at, func(now time.Time) {
		l.handleEvent(now)
	})
}

func (l *calendarEventListener) dispatchLocked(now time.Time) []queuedCalendarEvent {
	nowUTC := now.UTC()
	var due []queuedCalendarEvent
	for len(l.events) > 0 && !l.events[0].triggerTime.After(nowUTC) {
		due = append(due, l.events[0])
		l.events = l.events[1:]
	}
	return due
}

func (l *calendarEventListener) fireEvents(due []queuedCalendarEvent) {
	loc := l.hass.TimeZone()
	plat := Domain
	if l.info != nil && l.info.PlatformType != "" {
		plat = l.info.PlatformType
	}
	for _, q := range due {
		payload := l.info.Payload(
			"platform", plat,
			"event", l.eventType,
			"offset", l.offsetTD,
			"entity_id", q.entityID,
			"calendar_event", q.event.AsDict(loc),
		)
		l.action(payload, nil)
	}
}

func (l *calendarEventListener) handleEvent(now time.Time) {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	due := l.dispatchLocked(now)
	if l.unsubEvent != nil {
		l.unsubEvent()
		l.unsubEvent = nil
	}
	l.scheduleNextLocked()
	l.mu.Unlock()

	l.fireEvents(due)
}

func (l *calendarEventListener) handleRefresh(now time.Time) {
	loc := l.hass.TimeZone()
	nowLocal := now.In(loc)

	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	due := l.dispatchLocked(nowLocal)
	if l.unsubEvent != nil {
		l.unsubEvent()
		l.unsubEvent = nil
	}
	l.span = l.span.nextUpcoming(nowLocal, triggerUpdateInterval)
	nextSpan := l.span
	l.mu.Unlock()

	l.fireEvents(due)

	fetched := l.fetchQueued(nextSpan)

	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.events = append(l.events, fetched...)
	l.scheduleNextLocked()
	l.mu.Unlock()
}
