// Package history is the history integration: the REST view and the
// websocket commands the frontend draws its history graphs from, on top of
// the recorder's queries.
package history

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the integration domain.
const Domain = "history"

const (
	// eventCoalesceTime is EVENT_COALESCE_TIME.
	eventCoalesceTime = 350 * time.Millisecond
	// maxPendingHistoryStates is MAX_PENDING_HISTORY_STATES.
	maxPendingHistoryStates = 2048
	oneDay                  = 24 * time.Hour
)

// Options are what the integration is set up with.
type Options struct {
	Hass     *core.Hass
	Recorder *recorder.Recorder
	WS       *wsapi.API
	HTTP     *httpapi.Server
	Frontend *frontend.Frontend
	Log      *slog.Logger
}

type history struct {
	h   *core.Hass
	r   *recorder.Recorder
	log *slog.Logger
}

// Setup is async_setup: the period view, the panel and the websocket
// commands.
//
// shortcut: the history YAML section (deprecated include/exclude and
// use_include_order) is not read; HA ignores it too apart from validation.
func Setup(o Options) error {
	if o.Log == nil {
		o.Log = o.Hass.Log
	}
	hi := &history{h: o.Hass, r: o.Recorder, log: o.Log.With("logger", "homeassistant.components.history.websocket_api")}
	if o.HTTP != nil {
		if err := o.HTTP.RegisterView(hi.view()); err != nil {
			return err
		}
		if err := o.HTTP.RegisterView(hi.viewAt()); err != nil {
			return err
		}
	}
	if o.Frontend != nil {
		title, icon := "history", "mdi:chart-box"
		if err := o.Frontend.RegisterPanel(frontend.Panel{ComponentName: Domain, Title: &title, Icon: &icon,
			DefaultVisible: true, ShowInSidebar: true}, false); err != nil {
			return err
		}
	}
	if o.WS != nil {
		o.WS.Register(&wsapi.Command{Type: "history/history_during_period", Fields: fields, Async: true,
			Handler: hi.handleDuringPeriod})
		o.WS.Register(&wsapi.Command{Type: "history/stream", Fields: fields, Async: true, Handler: hi.handleStream})
	}
	return nil
}

var fields = []schema.Field{
	schema.F(schema.Required("start_time"), schema.Str),
	schema.F(schema.Optional("end_time"), schema.Str),
	schema.F(schema.Required("entity_ids"), schema.ListOf(schema.Str)),
	schema.F(schema.Default("include_start_time_state", true), schema.Bool),
	schema.F(schema.Default("significant_changes_only", true), schema.Bool),
	schema.F(schema.Default("minimal_response", false), schema.Bool),
	schema.F(schema.Default("no_attributes", false), schema.Bool),
}

func (hi *history) now() time.Time { return hi.h.Now().UTC().Truncate(time.Microsecond) }

// parseTime is dt_util.parse_datetime followed by as_utc: a naive time is
// in the instance's time zone. ok false: not a datetime; err: one with a
// field out of range (HA's ValueError).
func (hi *history) parseTime(s string) (time.Time, bool, error) {
	dt, ok, err := dtutil.ParseDatetimeErr(s)
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	if dt.Naive() {
		w := dt.Wall()
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(),
			hi.h.TimeZone()).UTC(), true, nil
	}
	return dt.Instant().UTC(), true, nil
}

// validIDs is the entity_ids check: each is a state or a valid entity id.
func (hi *history) validIDs(ids []string) bool {
	for _, id := range ids {
		if hi.h.States.Get(id) == nil && !core.ValidEntityID(id) {
			return false
		}
	}
	return true
}

// filterByPermission is filter_entity_ids_by_permission (POLICY_READ).
func filterByPermission(u *auth.User, ids []string) []string {
	if u == nil {
		return nil
	}
	p := u.Permissions()
	if u.IsAdmin() || p.AccessAllEntities(auth.PolicyRead) {
		return ids
	}
	var out []string
	for _, id := range ids {
		if p.CheckEntity(id, auth.PolicyRead) {
			out = append(out, id)
		}
	}
	return out
}

// mayHaveChangesAfter is entities_may_have_state_changes_after.
func (hi *history) mayHaveChangesAfter(ids []string, start time.Time, noAttributes bool) bool {
	for _, id := range ids {
		s := hi.h.States.Get(id)
		if s == nil {
			return true
		}
		t := s.LastUpdated
		if noAttributes {
			t = s.LastChanged
		}
		if t.After(start) {
			return true
		}
	}
	return false
}

type options struct {
	includeStart, sigOnly, minimal, noAttributes bool
}

func msgOptions(m *wsapi.Msg) options {
	b := func(k string) bool { v, _ := m.Get(k).(bool); return v }
	return options{b("include_start_time_state"), b("significant_changes_only"), b("minimal_response"), b("no_attributes")}
}

func (hi *history) query(ctx context.Context, start, end time.Time, ids []string, o options, compressed bool) (*pyval.Dict, error) {
	return hi.r.SignificantStates(ctx, recorder.HistoryQuery{Start: start, End: end, EntityIDs: ids,
		IncludeStartTimeState: o.includeStart, SignificantChangesOnly: o.sigOnly, MinimalResponse: o.minimal,
		NoAttributes: o.noAttributes, Compressed: compressed})
}

// handleDuringPeriod is ws_get_history_during_period.
func (hi *history) handleDuringPeriod(c *wsapi.Conn, m *wsapi.Msg) error {
	start, ok, err := hi.parseTime(m.Str("start_time"))
	if err != nil {
		return err
	}
	if !ok {
		c.SendError(m.ID, "invalid_start_time", "Invalid start_time")
		return nil
	}
	var end time.Time
	if s := m.Str("end_time"); s != "" {
		if end, ok, err = hi.parseTime(s); err != nil {
			return err
		} else if !ok {
			c.SendError(m.ID, "invalid_end_time", "Invalid end_time")
			return nil
		}
	}
	if start.After(hi.now()) {
		c.SendResult(m.ID, pyval.NewDict())
		return nil
	}
	ids := pyval.Strings(m.Get("entity_ids"))
	if !hi.validIDs(ids) {
		c.SendError(m.ID, "invalid_entity_ids", "Invalid entity_ids")
		return nil
	}
	if ids = filterByPermission(c.User, ids); len(ids) == 0 {
		c.SendResult(m.ID, pyval.NewDict())
		return nil
	}
	o := msgOptions(m)
	if (!end.IsZero() && !hi.r.HasStatesBefore(end)) || (!o.includeStart && !hi.mayHaveChangesAfter(ids, start, o.noAttributes)) {
		c.SendResult(m.ID, pyval.NewDict())
		return nil
	}
	states, err := hi.query(context.Background(), start, end, ids, o, true)
	if err != nil {
		return err
	}
	c.SendResult(m.ID, states)
	return nil
}

// stream is HistoryLiveStream.
type stream struct {
	mu      sync.Mutex
	subs    []func()
	done    chan struct{}
	closed  bool
	queue   chan *core.Event
	endStop func()
}

// unsub is ws_stream's _unsub.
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

func ts(t time.Time) float64 { return float64(t.UnixMicro()) / 1e6 }

// streamMessage is _generate_stream_message.
func streamMessage(states *pyval.Dict, start, end time.Time) *pyval.Dict {
	return pyval.DictOf("states", states, "start_time", ts(start), "end_time", ts(end))
}

// sendEmpty is _async_send_empty_response.
func (hi *history) sendEmpty(c *wsapi.Conn, id int64, start, end time.Time) {
	c.SendResult(id, nil)
	if end.IsZero() {
		end = hi.now()
	}
	c.SendEvent(id, streamMessage(pyval.NewDict(), start, end))
}

// sendHistorical is _async_send_historical_states with
// _generate_historical_response: the time of the newest state sent
// (zero: none).
func (hi *history) sendHistorical(ctx context.Context, c *wsapi.Conn, id int64, start, end time.Time, ids []string, o options,
	sendEmpty bool) (time.Time, error) {
	states, err := hi.query(ctx, start, end, ids, o, true)
	if err != nil {
		return time.Time{}, err
	}
	last := 0.0
	for _, v := range states.Values() {
		l, _ := v.(*pyval.List)
		if l == nil || len(l.Items) == 0 {
			continue
		}
		d := l.Items[len(l.Items)-1].(*pyval.Dict)
		lu, _ := d.GetStr("lu")
		if f, _ := lu.(float64); f > last {
			last = f
		}
	}
	lastT := end
	if last == 0 {
		if !sendEmpty {
			return time.Time{}, nil
		}
	} else {
		lastT = recorder.FromTS(last)
	}
	c.SendEvent(id, streamMessage(states, start, lastT))
	if last == 0 {
		return time.Time{}, nil
	}
	return lastT, nil
}

// compressedState is _history_compressed_state.
func compressedState(s *core.State, noAttributes bool) *pyval.Dict {
	d := pyval.DictOf("s", s.State)
	if !noAttributes || recorder.NeedAttributeDomains[s.Domain] {
		_ = d.Set("a", s.Attributes)
	}
	_ = d.Set("lu", ts(s.LastUpdated))
	if !s.LastChanged.Equal(s.LastUpdated) {
		_ = d.Set("lc", ts(s.LastChanged))
	}
	return d
}

// handleStream is ws_stream.
func (hi *history) handleStream(c *wsapi.Conn, m *wsapi.Msg) error {
	id := m.ID
	now := hi.now()
	start, ok, err := hi.parseTime(m.Str("start_time"))
	if err != nil {
		return err
	}
	if !ok || start.After(now) {
		c.SendError(id, "invalid_start_time", "Invalid start_time")
		return nil
	}
	var end time.Time
	if s := m.Str("end_time"); s != "" {
		if end, ok, err = hi.parseTime(s); err != nil {
			return err
		}
		if !ok || end.Before(start) {
			c.SendError(id, "invalid_end_time", "Invalid end_time")
			return nil
		}
	}
	ids := pyval.Strings(m.Get("entity_ids"))
	if !hi.validIDs(ids) {
		c.SendError(id, "invalid_entity_ids", "Invalid entity_ids")
		return nil
	}
	if ids = filterByPermission(c.User, ids); len(ids) == 0 {
		hi.sendEmpty(c, id, start, end)
		return nil
	}
	o := msgOptions(m)
	if !end.IsZero() && !end.After(now) {
		if !o.includeStart && !hi.mayHaveChangesAfter(ids, start, o.noAttributes) {
			hi.sendEmpty(c, id, start, end)
			return nil
		}
		c.Subscribe(id, func() {})
		c.SendResult(id, nil)
		_, err := hi.sendHistorical(context.Background(), c, id, start, end, ids, o, true)
		return err
	}

	s := &stream{done: make(chan struct{}), queue: make(chan *core.Event, maxPendingHistoryStates)}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-s.done
		cancel()
	}()
	if !end.IsZero() {
		stop := hi.h.TrackPointInUTCTime(end, func(time.Time) { s.unsub() })
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			stop()
			return nil
		}
		s.endStop = stop
		s.mu.Unlock()
	}
	// _async_subscribe_events
	cancelTrack := hi.h.TrackStateChangeEvent(ids, func(ev *core.Event) {
		newV, _ := ev.Data.GetStr("new_state")
		oldV, _ := ev.Data.GetStr("old_state")
		newS, _ := newV.(*core.State)
		oldS, _ := oldV.(*core.State)
		if newS == nil || oldS == nil {
			return
		}
		if (o.sigOnly || o.minimal) && newS.State == oldS.State && !recorder.SignificantDomains[newS.Domain] {
			return
		}
		// _queue_or_cancel
		select {
		case s.queue <- ev:
		default:
			hi.log.Debug("Client exceeded max pending messages of 2048")
			go s.unsub()
		}
	})
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancelTrack()
		return nil
	}
	s.subs = append(s.subs, cancelTrack)
	s.mu.Unlock()
	setup := hi.now()
	c.Subscribe(id, s.unsub)
	c.SendResult(id, nil)
	last, err := hi.sendHistorical(ctx, c, id, start, setup, ids, o, true)
	if err != nil {
		s.unsub()
		return err
	}
	if s.cancelled() {
		return nil
	}
	go hi.consume(c, id, s, setup, o.noAttributes)
	// async_get_commit_future: wait for what is queued to be committed.
	hi.r.Flush(ctx)
	if s.cancelled() {
		return nil
	}
	from := start
	if !last.IsZero() {
		from = last
	}
	o.includeStart = false
	_, err = hi.sendHistorical(ctx, c, id, from.Add(time.Microsecond), setup, ids, o, last.IsZero())
	if s.cancelled() {
		return nil
	}
	if err != nil {
		s.unsub()
	}
	return err
}

// consume is _async_events_consumer.
func (hi *history) consume(c *wsapi.Conn, id int64, s *stream, setup time.Time, noAttributes bool) {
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
		// _events_to_compressed_states
		states := pyval.NewDict()
		for _, ev := range events {
			v, _ := ev.Data.GetStr("new_state")
			st := v.(*core.State)
			lv, _ := states.GetStr(st.EntityID)
			l, _ := lv.(*pyval.List)
			if l == nil {
				l = pyval.NewList()
				_ = states.Set(st.EntityID, l)
			}
			l.Items = append(l.Items, compressedState(st, noAttributes))
		}
		if states.Len() > 0 {
			c.SendEvent(id, pyval.DictOf("states", states))
		}
	}
}

// view is HistoryPeriodView at /api/history/period; viewAt its
// extra url with the start time.
func (hi *history) view() *httpapi.View {
	return &httpapi.View{URL: "/api/history/period", Name: "api:history:view-period",
		Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
			return hi.period(w, r, "")
		}}}
}

func (hi *history) viewAt() *httpapi.View {
	return &httpapi.View{URL: "/api/history/period/{datetime}", Name: "api:history:view-period",
		Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
			return hi.period(w, r, r.PathValue("datetime"))
		}}}
}

// period is HistoryPeriodView.get.
func (hi *history) period(w http.ResponseWriter, r *http.Request, datetime string) error {
	var start time.Time
	hasStart := false
	if datetime != "" {
		t, ok, err := hi.parseTime(datetime)
		if err != nil {
			return err
		}
		if !ok {
			return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid datetime", "")
		}
		start, hasStart = t, true
	}
	q := r.URL.Query()
	raw := q.Get("filter_entity_id")
	if raw == "" {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "filter_entity_id is missing", "")
	}
	ids := strings.Split(strings.ToLower(strings.TrimSpace(raw)), ",")
	if !hi.validIDs(ids) {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid filter_entity_id", "")
	}
	u, _ := httpapi.Info(r).User.(*auth.User)
	if ids = filterByPermission(u, ids); len(ids) == 0 {
		return httpapi.JSON(w, r, http.StatusOK, pyval.NewList())
	}
	now := hi.now()
	if !hasStart {
		start = now.Add(-oneDay)
	}
	if start.After(now) {
		return httpapi.JSON(w, r, http.StatusOK, pyval.NewList())
	}
	var end time.Time
	if s := q.Get("end_time"); s != "" {
		t, ok, err := hi.parseTime(s)
		if err != nil {
			return err
		}
		if !ok {
			return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid end_time", "")
		}
		end = t
	} else {
		end = start.Add(oneDay)
	}
	o := options{includeStart: !q.Has("skip_initial_state"), sigOnly: q.Get("significant_changes_only") != "0",
		minimal: q.Has("minimal_response"), noAttributes: q.Has("no_attributes")}
	if !hi.r.HasStatesBefore(end) || (!o.includeStart && !hi.mayHaveChangesAfter(ids, start, o.noAttributes)) {
		return httpapi.JSON(w, r, http.StatusOK, pyval.NewList())
	}
	states, err := hi.query(r.Context(), start, end, ids, o, false)
	if err != nil {
		return err
	}
	out := pyval.NewList()
	out.Items = append(out.Items, states.Values()...)
	return httpapi.JSON(w, r, http.StatusOK, out)
}
