package logbook

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	// maxPendingLogbookEvents is MAX_PENDING_LOGBOOK_EVENTS.
	maxPendingLogbookEvents = 2048
	// eventCoalesceTime is EVENT_COALESCE_TIME.
	eventCoalesceTime = 350 * time.Millisecond
	// bigQuerySpan is BIG_QUERY_HOURS; bigQueryRecent
	// BIG_QUERY_RECENT_HOURS.
	bigQuerySpan   = 25 * time.Hour
	bigQueryRecent = 24 * time.Hour
)

var streamFields = []schema.Field{
	schema.F(schema.Required("start_time"), schema.Str),
	schema.F(schema.Optional("end_time"), schema.Str),
	schema.F(schema.Optional("entity_ids"), schema.ListOf(schema.Str)),
	schema.F(schema.Optional("device_ids"), schema.ListOf(schema.Str)),
}

var getEventsFields = append(append([]schema.Field{}, streamFields...),
	schema.F(schema.Optional("context_id"), schema.Str))

var actionCallsFields = []schema.Field{
	schema.F(schema.Required("start_time"), schema.Str),
	schema.F(schema.Optional("end_time"), schema.Str),
}

func (lb *logbook) now() time.Time { return lb.h.Now().UTC().Truncate(time.Microsecond) }

// parseTime is dt_util.parse_datetime followed by as_utc: a naive time is
// in the instance's time zone. ok false: not a datetime; err: one with a
// field out of range (HA's ValueError).
func (lb *logbook) parseTime(s string) (time.Time, bool, error) {
	dt, ok, err := dtutil.ParseDatetimeErr(s)
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	if dt.Naive() {
		w := dt.Wall()
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(),
			lb.h.TimeZone()).UTC(), true, nil
	}
	return dt.Instant().UTC(), true, nil
}

func strList(v any) []string {
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, x := range l.Items {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// startEnd parses a command's start_time and end_time (end zero: none);
// false when an error was sent.
func (lb *logbook) startEnd(c *wsapi.Conn, m *wsapi.Msg) (start, end time.Time, ok bool, err error) {
	start, ok, err = lb.parseTime(m.Str("start_time"))
	if err != nil {
		return
	}
	if !ok {
		c.SendError(m.ID, "invalid_start_time", "Invalid start_time")
		return
	}
	if s := m.Str("end_time"); s != "" {
		if end, ok, err = lb.parseTime(s); err != nil {
			return
		} else if !ok {
			c.SendError(m.ID, "invalid_end_time", "Invalid end_time")
			return
		}
	}
	return start, end, true, nil
}

// handleGetEvents is ws_get_events.
func (lb *logbook) handleGetEvents(c *wsapi.Conn, m *wsapi.Msg) error {
	now := lb.now()
	start, end, ok, err := lb.startEnd(c, m)
	if err != nil || !ok {
		return err
	}
	if end.IsZero() {
		end = now
	}
	if start.After(now) {
		c.SendResult(m.ID, pyval.NewList())
		return nil
	}
	deviceIDs := strList(m.Get("device_ids"))
	entityIDs := strList(m.Get("entity_ids"))
	if len(entityIDs) > 0 {
		if entityIDs = lb.filterEntities(entityIDs); len(entityIDs) == 0 && len(deviceIDs) == 0 {
			c.SendResult(m.ID, pyval.NewList())
			return nil
		}
	}
	p := lb.newProcessor(lb.determineEventTypes(entityIDs, deviceIDs), entityIDs, deviceIDs, m.Str("context_id"), true, false,
		false, false)
	events, err := p.getEvents(context.Background(), start, end)
	if err != nil {
		return err
	}
	c.SendResult(m.ID, events)
	return nil
}

// handleGetActionCalls is ws_get_action_calls.
func (lb *logbook) handleGetActionCalls(c *wsapi.Conn, m *wsapi.Msg) error {
	now := lb.now()
	start, end, ok, err := lb.startEnd(c, m)
	if err != nil || !ok {
		return err
	}
	if end.IsZero() {
		end = now
	}
	if start.After(now) {
		c.SendResult(m.ID, pyval.NewList())
		return nil
	}
	p := lb.newProcessor([]string{core.EventCallService}, nil, nil, "", true, false, false, true)
	events, err := p.getEvents(context.Background(), start, end)
	if err != nil {
		return err
	}
	c.SendResult(m.ID, events)
	return nil
}

// stream is LogbookLiveStream.
type stream struct {
	mu      sync.Mutex
	subs    []func()
	done    chan struct{}
	closed  bool
	queue   chan *core.Event
	endStop func()
}

// unsub is ws_event_stream's _unsub.
func (s *stream) unsub() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.subs {
		f()
	}
	s.subs = nil
	if !s.closed {
		s.closed = true
		close(s.done)
	}
	if s.endStop != nil {
		s.endStop()
		s.endStop = nil
	}
}

func (s *stream) cancelled() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// streamMessage is _generate_stream_message.
func streamMessage(events *pyval.List, start, end time.Time) *pyval.Dict {
	return pyval.DictOf("events", events, "start_time", ts(start), "end_time", ts(end))
}

// streamEvents is _ws_stream_get_events: the message and the time of the
// newest event (zero: none).
func (lb *logbook) streamEvents(ctx context.Context, p *processor, start, end time.Time, partial bool) (*pyval.Dict, time.Time,
	error) {
	events, err := p.getEvents(ctx, start, end)
	if err != nil {
		return nil, time.Time{}, err
	}
	var last time.Time
	if n := len(events.Items); n > 0 {
		w, _ := events.Items[n-1].(*pyval.Dict).GetStr("when")
		f, _ := w.(float64)
		last = recorder.FromTS(f)
	}
	msg := streamMessage(events, start, end)
	if partial {
		_ = msg.Set("partial", true)
	}
	return msg, last, nil
}

// sendHistorical is _async_send_historical_events: the time of the newest
// event sent (zero: none).
func (lb *logbook) sendHistorical(ctx context.Context, c *wsapi.Conn, id int64, start, end time.Time, p *processor, partial,
	force bool) (time.Time, error) {
	big := len(p.entityIDs) == 0 && len(p.deviceIDs) == 0 && end.Sub(start) > bigQuerySpan
	if !big {
		msg, last, err := lb.streamEvents(ctx, p, start, end, partial)
		if err != nil {
			return time.Time{}, err
		}
		if !last.IsZero() || !partial || force {
			c.SendEvent(id, msg)
		}
		return last, nil
	}
	recentStart := end.Add(-bigQueryRecent)
	msg, recentLast, err := lb.streamEvents(ctx, p, recentStart, end, true)
	if err != nil {
		return time.Time{}, err
	}
	if !recentLast.IsZero() {
		c.SendEvent(id, msg)
	}
	msg, olderLast, err := lb.streamEvents(ctx, p, start, recentStart, partial)
	if err != nil {
		return time.Time{}, err
	}
	if !olderLast.IsZero() || !partial || force {
		c.SendEvent(id, msg)
	}
	if !recentLast.IsZero() {
		return recentLast, nil
	}
	return olderLast, nil
}

// handleStream is ws_event_stream.
func (lb *logbook) handleStream(c *wsapi.Conn, m *wsapi.Msg) error {
	id := m.ID
	now := lb.now()
	start, ok, err := lb.parseTime(m.Str("start_time"))
	if err != nil {
		return err
	}
	if !ok || start.After(now) {
		c.SendError(id, "invalid_start_time", "Invalid start_time")
		return nil
	}
	var end time.Time
	if s := m.Str("end_time"); s != "" {
		if end, ok, err = lb.parseTime(s); err != nil {
			return err
		}
		if !ok || end.Before(start) {
			c.SendError(id, "invalid_end_time", "Invalid end_time")
			return nil
		}
	}
	deviceIDs := strList(m.Get("device_ids"))
	entityIDs := strList(m.Get("entity_ids"))
	if len(entityIDs) > 0 {
		if entityIDs = lb.filterEntities(entityIDs); len(entityIDs) == 0 && len(deviceIDs) == 0 {
			// _async_send_empty_response
			c.SendResult(id, nil)
			e := end
			if e.IsZero() {
				e = lb.now()
			}
			c.SendEvent(id, streamMessage(pyval.NewList(), start, e))
			return nil
		}
	}
	eventTypes := lb.determineEventTypes(entityIDs, deviceIDs)
	ended := !end.IsZero() && !end.After(now)
	p := lb.newProcessor(eventTypes, entityIDs, deviceIDs, "", true, false, !ended, false)
	if ended {
		c.Subscribe(id, func() {})
		c.SendResult(id, nil)
		_, err := lb.sendHistorical(context.Background(), c, id, start, end, p, false, false)
		return err
	}

	s := &stream{done: make(chan struct{}), queue: make(chan *core.Event, maxPendingLogbookEvents)}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-s.done
		cancel()
	}()
	if !end.IsZero() {
		s.endStop = lb.h.TrackPointInUTCTime(end, func(time.Time) { s.unsub() })
	}
	// _queue_or_cancel
	enqueue := func(ev *core.Event) {
		select {
		case s.queue <- ev:
		default:
			lb.log.Debug("Client exceeded max pending messages of 2048")
			go s.unsub()
		}
	}
	var filter func(string) bool
	if !p.limitedSelect() {
		filter = lb.entityFilter
	}
	types := eventTypes
	if !contains(types, core.EventCallService) {
		types = append(append([]string{}, types...), core.EventCallService)
	}
	subs := lb.subscribeEvents(enqueue, types, filter, entityIDs, deviceIDs)
	s.mu.Lock()
	s.subs = append(s.subs, subs...)
	s.mu.Unlock()
	setup := lb.now()
	c.Subscribe(id, s.unsub)
	c.SendResult(id, nil)
	last, err := lb.sendHistorical(ctx, c, id, start, setup, p, true, true)
	if err != nil {
		return err
	}
	if s.cancelled() {
		return nil
	}
	go lb.consume(c, id, s, setup, p)
	// async_get_commit_future: wait for what is queued to be committed.
	lb.r.Flush(ctx)
	if s.cancelled() {
		return nil
	}
	from := start
	if !last.IsZero() {
		from = last
	}
	_, err = lb.sendHistorical(ctx, c, id, from.Add(time.Microsecond), setup, p, false, false)
	if s.cancelled() {
		return nil
	}
	p.switchToLive()
	return err
}

func contains(l []string, s string) bool {
	return slices.Contains(l, s)
}

// consume is _async_events_consumer.
func (lb *logbook) consume(c *wsapi.Conn, id int64, s *stream, setup time.Time, p *processor) {
	setupTS := ts(setup)
	for {
		var first *core.Event
		select {
		case first = <-s.queue:
		case <-s.done:
			return
		}
		if ts(first.TimeFired) <= setupTS {
			continue
		}
		events := []*core.Event{first}
		select {
		case <-time.After(eventCoalesceTime):
		case <-s.done:
			return
		}
	drain:
		for {
			select {
			case ev := <-s.queue:
				events = append(events, ev)
			default:
				break drain
			}
		}
		rows := make([]*row, len(events))
		for i, ev := range events {
			rows[i] = eventToRow(ev)
		}
		if out := p.humanify(rows, nil); len(out.Items) > 0 {
			c.SendEvent(id, pyval.DictOf("events", out))
		}
	}
}

// extractAttr is extract_attr.
func extractAttr(eventType string, data *pyval.Dict, attr string) []any {
	v, _ := data.GetStr(attr)
	if v == nil {
		if eventType != core.EventCallService {
			return nil
		}
		if sd, _ := data.GetStr("service_data"); pyval.Truthy(sd) {
			if d, ok := sd.(*pyval.Dict); ok {
				v, _ = d.GetStr(attr)
			}
		}
		if v == nil {
			return nil
		}
	}
	if l, ok := v.(*pyval.List); ok {
		return l.Items
	}
	var out []any
	for _, p := range splitComma(pyval.Str(v)) {
		out = append(out, p)
	}
	return out
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// forwarder is event_forwarder_filtered.
func forwarder(target func(*core.Event), filter func(string) bool, entityIDs, deviceIDs []string) func(*core.Event) {
	if filter == nil && len(entityIDs) == 0 && len(deviceIDs) == 0 {
		return target
	}
	if filter != nil {
		return func(ev *core.Event) {
			ids := extractAttr(ev.Type, ev.Data, "entity_id")
			if len(ids) > 0 {
				anyMatch := false
				for _, id := range ids {
					if filter(pyval.Str(id)) {
						anyMatch = true
						break
					}
				}
				if !anyMatch {
					return
				}
			}
			if d, _ := ev.Data.GetStr("domain"); pyval.Truthy(d) && !filter(pyval.Str(d)+"._") {
				return
			}
			target(ev)
		}
	}
	ents, devs := map[string]bool{}, map[string]bool{}
	for _, e := range entityIDs {
		ents[e] = true
	}
	for _, d := range deviceIDs {
		devs[d] = true
	}
	hit := func(xs []any, set map[string]bool) bool {
		for _, x := range xs {
			if s, ok := x.(string); ok && set[s] {
				return true
			}
		}
		return false
	}
	return func(ev *core.Event) {
		if hit(extractAttr(ev.Type, ev.Data, "entity_id"), ents) || hit(extractAttr(ev.Type, ev.Data, "device_id"), devs) {
			target(ev)
		}
	}
}

// isStateFiltered is _is_state_filtered.
func isStateFiltered(n, o *core.State) bool {
	return n.State == o.State || !n.LastChanged.Equal(n.LastUpdated) || alwaysContinuousDomains[n.Domain] ||
		(n.Domain == "sensor" && continuousAttrs(n.Attributes))
}

// subscribeEvents is async_subscribe_events: the unsubscribe functions.
func (lb *logbook) subscribeEvents(target func(*core.Event), eventTypes []string, filter func(string) bool, entityIDs,
	deviceIDs []string) []func() {
	fwd := forwarder(target, filter, entityIDs, deviceIDs)
	var subs []func()
	for _, t := range eventTypes {
		if remove, err := lb.h.Bus.Listen(t, fwd, nil); err == nil {
			subs = append(subs, remove)
		}
	}
	if len(deviceIDs) > 0 && len(entityIDs) == 0 {
		return subs
	}
	states := func(ev *core.Event) {
		nv, _ := ev.Data.GetStr("new_state")
		ov, _ := ev.Data.GetStr("old_state")
		n, _ := nv.(*core.State)
		o, _ := ov.(*core.State)
		if n == nil || o == nil {
			return
		}
		if isStateFiltered(n, o) || (filter != nil && !filter(n.EntityID)) {
			return
		}
		target(ev)
	}
	if len(entityIDs) > 0 {
		return append(subs, lb.h.TrackStateChangeEvent(entityIDs, states))
	}
	if remove, err := lb.h.Bus.Listen(core.EventStateChanged, states, nil); err == nil {
		subs = append(subs, remove)
	}
	return subs
}
