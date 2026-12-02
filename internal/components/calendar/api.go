package calendar

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// RegisterAPI registers the calendar frontend panel, REST views
// (/api/calendars, /api/calendars/{entity_id}), and WebSocket commands
// (calendar/event/{create,delete,update,subscribe}) when the calendar
// component is set up.
func RegisterAPI(m *entity.Manager, srv *httpapi.Server, ws *wsapi.API, fe *frontend.Frontend) {
	m.OnComponent(Domain, func(c *entity.Component) {
		if fe != nil {
			title := "calendar"
			icon := "mdi:calendar"
			_ = fe.RegisterPanel(frontend.Panel{
				ComponentName:  Domain,
				Title:          &title,
				Icon:           &icon,
				DefaultVisible: true,
				ShowInSidebar:  true,
			}, false)
		}

		if srv != nil {
			_ = srv.RegisterView(&httpapi.View{
				URL:  "/api/calendars",
				Name: "api:calendars",
				Methods: map[string]httpapi.HandlerFunc{
					http.MethodGet: func(w http.ResponseWriter, r *http.Request) error {
						return handleListView(w, r, m, c)
					},
				},
			})
			_ = srv.RegisterView(&httpapi.View{
				URL:  "/api/calendars/{entity_id}",
				Name: "api:calendars:calendar",
				Methods: map[string]httpapi.HandlerFunc{
					http.MethodGet: func(w http.ResponseWriter, r *http.Request) error {
						return handleEventView(w, r, m, c)
					},
				},
			})
		}

		if ws != nil {
			registerWS(m, c, ws)
		}
	})
}

func handleListView(w http.ResponseWriter, r *http.Request, m *entity.Manager, c *entity.Component) error {
	user, _ := httpapi.Info(r).User.(*auth.User)
	h := m.Hass()

	type entry struct {
		name     string
		entityID string
	}
	var list []entry
	for _, e := range c.Entities() {
		eid := e.EntityBase().EntityID()
		if user != nil && !user.Permissions().CheckEntity(eid, auth.PolicyRead) {
			continue
		}
		st := h.States.Get(eid)
		if st == nil {
			continue
		}
		list = append(list, entry{name: st.Name(), entityID: eid})
	}
	slices.SortFunc(list, func(a, b entry) int {
		return strings.Compare(a.name, b.name)
	})

	items := make([]any, len(list))
	for i, it := range list {
		items[i] = pyval.DictOf("name", it.name, "entity_id", it.entityID)
	}
	return httpapi.JSON(w, r, http.StatusOK, pyval.NewList(items...))
}

func handleEventView(w http.ResponseWriter, r *http.Request, m *entity.Manager, c *entity.Component) error {
	eid := r.PathValue("entity_id")
	user, _ := httpapi.Info(r).User.(*auth.User)
	if user != nil && !user.Permissions().CheckEntity(eid, auth.PolicyRead) {
		return &core.Unauthorized{EntityID: eid}
	}

	e := c.Entity(eid)
	cal, ok := e.(Calendar)
	if !ok {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}

	q := r.URL.Query()
	startStr := q.Get("start")
	endStr := q.Get("end")
	if startStr == "" || endStr == "" {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	startDT, okS := dtutil.ParseDatetime(startStr)
	endDT, okE := dtutil.ParseDatetime(endStr)
	if !okS || !okE {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}

	loc := m.Hass().TimeZone()
	start := dtToLocal(startDT, loc)
	end := dtToLocal(endDT, loc)
	if start.After(end) {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}

	events, err := cal.CalendarEntity().GetEvents(r.Context(), start, end)
	if err != nil {
		return httpapi.JSONMessage(w, r, http.StatusInternalServerError, fmt.Sprintf("Error reading events: %v", err), "")
	}

	items := make([]any, len(events))
	for i, ev := range events {
		items[i] = ev.AsAPIDict(loc)
	}
	return httpapi.JSON(w, r, http.StatusOK, pyval.NewList(items...))
}

func wsEventValidator(locFn func() *time.Location) schema.Validator {
	dateOrDT := schema.Any(schema.Date, schema.Datetime)
	rruleVal := func(v any) (any, error) {
		s, ok := v.(string)
		if !ok {
			return nil, schema.Errorf("rrule value expected a string")
		}
		if err := ValidateRRule(s); err != nil {
			return nil, err
		}
		return s, nil
	}
	d := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(EventStart), dateOrDT),
		schema.F(schema.Required(EventEnd), dateOrDT),
		schema.F(schema.Required(EventSummary), schema.Str),
		schema.F(schema.Optional(EventDescription), schema.Str),
		schema.F(schema.Optional(EventLocation), schema.Str),
		schema.F(schema.Optional(EventRRule), rruleVal),
	)
	return func(v any) (any, error) {
		out, err := d.Validate(v)
		if err != nil {
			return nil, err
		}
		ev := out.(*pyval.Dict)
		sVal := ev.Value(EventStart)
		eVal := ev.Value(EventEnd)
		_, sIsDate := sVal.(pyval.Date)
		_, eIsDate := eVal.(pyval.Date)
		_, sIsDT := sVal.(pyval.DateTime)
		_, eIsDT := eVal.(pyval.DateTime)
		if (sIsDate != eIsDate) || (sIsDT != eIsDT) {
			return nil, schema.Errorf("Expected all values to be the same type: ('dtstart', 'dtend')")
		}
		if sIsDate {
			sd := sVal.(pyval.Date)
			ed := eVal.(pyval.Date)
			st := time.Date(sd.Year, sd.Month, sd.Day, 0, 0, 0, 0, time.UTC)
			et := time.Date(ed.Year, ed.Month, ed.Day, 0, 0, 0, 0, time.UTC)
			if et.Sub(st) < minNewEventDuration {
				return nil, schema.Errorf("Expected minimum event duration of 0:00:01")
			}
			return ev, nil
		}
		sdt := sVal.(pyval.DateTime)
		edt := eVal.(pyval.DateTime)
		if !consistentTZ(sdt, edt) {
			return nil, schema.Errorf("Expected all values to have the same timezone")
		}
		loc := locFn()
		st := dtToLocal(sdt, loc)
		et := dtToLocal(edt, loc)
		if et.Sub(st) < minNewEventDuration {
			return nil, schema.Errorf("Expected minimum event duration of 0:00:01")
		}
		return ev, nil
	}
}

func parseWSEventInput(ev *pyval.Dict, loc *time.Location) EventInput {
	summary, _ := ev.StrOK(EventSummary)
	in := EventInput{Summary: summary}
	if desc, ok := ev.StrOK(EventDescription); ok {
		in.Description = &desc
	}
	if locStr, ok := ev.StrOK(EventLocation); ok {
		in.Location = &locStr
	}
	if rr, ok := ev.StrOK(EventRRule); ok {
		in.RRule = &rr
	}
	if sd, ok := ev.Value(EventStart).(pyval.Date); ok {
		in.AllDay = true
		in.StartDate = sd
		in.EndDate = ev.Value(EventEnd).(pyval.Date)
	} else {
		in.Start = dtToLocal(ev.Value(EventStart).(pyval.DateTime), loc)
		in.End = dtToLocal(ev.Value(EventEnd).(pyval.DateTime), loc)
	}
	return in
}

func emptyAsNone(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("expected string")
	}
	if s == "" {
		return nil, nil
	}
	return s, nil
}

func calendarEntityIDValidator(v any) (any, error) {
	out, err := entity.IDValidator(v)
	if err != nil {
		return nil, err
	}
	s := out.(string)
	if !strings.HasPrefix(s, Domain+".") {
		return nil, schema.Errorf("Entity ID " + s + " does not belong to domain " + Domain)
	}
	return s, nil
}

func lookupMutableCalendar(conn *wsapi.Conn, c *entity.Component, msg *wsapi.Msg, feature int64, unsupportedMsg string) (entity.Entity, bool, error) {
	eid, _ := msg.Data.StrOK("entity_id")
	if conn.User != nil && !conn.User.Permissions().CheckEntity(eid, auth.PolicyControl) {
		return nil, false, &core.Unauthorized{EntityID: eid}
	}
	e := c.Entity(eid)
	cal, ok := e.(Calendar)
	if !ok {
		conn.SendError(msg.ID, wsapi.ErrNotFound, "Entity not found")
		return nil, false, nil
	}
	sf := cal.CalendarEntity().SupportedFeatures()
	if sf == nil || (*sf&feature) == 0 {
		conn.SendError(msg.ID, wsapi.ErrNotSupported, unsupportedMsg)
		return nil, false, nil
	}
	return e, true, nil
}

func registerWS(m *entity.Manager, c *entity.Component, ws *wsapi.API) {
	locFn := func() *time.Location { return m.Hass().TimeZone() }
	evVal := wsEventValidator(locFn)

	ws.Register(&wsapi.Command{
		Type:  "calendar/event/create",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("entity_id"), entity.IDValidator),
			schema.F(schema.Required("event"), evVal),
		},
		Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
			e, ok, err := lookupMutableCalendar(conn, c, msg, FeatureCreateEvent, "Calendar does not support event creation")
			if err != nil || !ok {
				return err
			}
			creator, ok := e.(EventCreator)
			if !ok {
				conn.SendError(msg.ID, wsapi.ErrNotSupported, "Calendar does not support event creation")
				return nil
			}
			evDict, _ := msg.Data.DictOK("event")
			in := parseWSEventInput(evDict, locFn())
			if err := creator.CreateEvent(context.Background(), in); err != nil {
				conn.SendError(msg.ID, "failed", err.Error())
				return nil
			}
			conn.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "calendar/event/delete",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("entity_id"), entity.IDValidator),
			schema.F(schema.Required(EventUID), schema.Str),
			schema.F(schema.Optional(EventRecurrenceID), emptyAsNone),
			schema.F(schema.Optional(EventRecurrenceRange), schema.Str),
		},
		Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
			e, ok, err := lookupMutableCalendar(conn, c, msg, FeatureDeleteEvent, "Calendar does not support event deletion")
			if err != nil || !ok {
				return err
			}
			deleter, ok := e.(EventDeleter)
			if !ok {
				conn.SendError(msg.ID, wsapi.ErrNotSupported, "Calendar does not support event deletion")
				return nil
			}
			uid, _ := msg.Data.StrOK(EventUID)
			recID, _ := msg.Data.StrOK(EventRecurrenceID)
			recRange, _ := msg.Data.StrOK(EventRecurrenceRange)
			if err := deleter.DeleteEvent(context.Background(), uid, recID, recRange); err != nil {
				conn.SendError(msg.ID, "failed", err.Error())
				return nil
			}
			conn.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "calendar/event/update",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("entity_id"), entity.IDValidator),
			schema.F(schema.Required(EventUID), schema.Str),
			schema.F(schema.Optional(EventRecurrenceID), emptyAsNone),
			schema.F(schema.Optional(EventRecurrenceRange), schema.Str),
			schema.F(schema.Required("event"), evVal),
		},
		Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
			e, ok, err := lookupMutableCalendar(conn, c, msg, FeatureUpdateEvent, "Calendar does not support event update")
			if err != nil || !ok {
				return err
			}
			updater, ok := e.(EventUpdater)
			if !ok {
				conn.SendError(msg.ID, wsapi.ErrNotSupported, "Calendar does not support event update")
				return nil
			}
			uid, _ := msg.Data.StrOK(EventUID)
			recID, _ := msg.Data.StrOK(EventRecurrenceID)
			recRange, _ := msg.Data.StrOK(EventRecurrenceRange)
			evDict, _ := msg.Data.DictOK("event")
			in := parseWSEventInput(evDict, locFn())
			if err := updater.UpdateEvent(context.Background(), uid, in, recID, recRange); err != nil {
				conn.SendError(msg.ID, "failed", err.Error())
				return nil
			}
			conn.SendResult(msg.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "calendar/event/subscribe",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("entity_id"), calendarEntityIDValidator),
			schema.F(schema.Required("start"), schema.Datetime),
			schema.F(schema.Required("end"), schema.Datetime),
		},
		Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
			eid, _ := msg.Data.StrOK("entity_id")
			if conn.User != nil && !conn.User.Permissions().CheckEntity(eid, auth.PolicyRead) {
				return &core.Unauthorized{EntityID: eid}
			}
			e := c.Entity(eid)
			cal, ok := e.(Calendar)
			if !ok {
				conn.SendError(msg.ID, wsapi.ErrNotFound, fmt.Sprintf("Calendar entity not found: %s", eid))
				return nil
			}
			loc := locFn()
			start := dtToLocal(msg.Data.Value("start").(pyval.DateTime), loc)
			end := dtToLocal(msg.Data.Value("end").(pyval.DateTime), loc)
			if !end.After(start) {
				conn.SendError(msg.ID, wsapi.ErrInvalidFormat, "Start must be before end")
				return nil
			}
			subID := msg.ID
			var cancelled atomic.Bool
			listener := func(events *pyval.List) {
				if cancelled.Load() {
					return
				}
				var evVal any
				if events != nil {
					evVal = events
				}
				conn.SendEvent(subID, pyval.DictOf("events", evVal))
			}
			unsub := cal.CalendarEntity().SubscribeEvents(start, end, listener)
			conn.Subscribe(subID, func() {
				cancelled.Store(true)
				unsub()
			})
			conn.SendResult(subID, nil)
			cal.CalendarEntity().PushSingleListener(start, end, listener)
			return nil
		},
	})
}
