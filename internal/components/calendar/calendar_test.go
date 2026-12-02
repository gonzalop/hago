package calendar

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/wsapi"
)

type stubClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stubClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

type fakeCalEntity struct {
	Entity
	mu      sync.Mutex
	events  []Event
	created []EventInput
	deleted []string
	updated []string
}

func newFakeCal(name string, feats int64, evs []Event) *fakeCalEntity {
	f := &fakeCalEntity{events: evs}
	f.Attr.Name = entity.Set(&name)
	f.Attr.SupportedFeatures = &feats
	return f
}

func (f *fakeCalEntity) Event() *Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		return nil
	}
	ev := f.events[0]
	return &ev
}

func (f *fakeCalEntity) GetEvents(_ context.Context, start, end time.Time) ([]Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	loc := start.Location()
	var out []Event
	for _, ev := range f.events {
		if ev.StartLocal(loc).Before(end) && ev.EndLocal(loc).After(start) {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (f *fakeCalEntity) CreateEvent(_ context.Context, in EventInput) error {
	f.mu.Lock()
	f.created = append(f.created, in)
	f.mu.Unlock()
	return nil
}

func (f *fakeCalEntity) DeleteEvent(_ context.Context, uid, recID, recRange string) error {
	f.mu.Lock()
	f.deleted = append(f.deleted, uid+":"+recID+":"+recRange)
	f.mu.Unlock()
	return nil
}

func (f *fakeCalEntity) UpdateEvent(_ context.Context, uid string, in EventInput, recID, recRange string) error {
	f.mu.Lock()
	f.updated = append(f.updated, uid+":"+in.Summary+":"+recID+":"+recRange)
	f.mu.Unlock()
	return nil
}

func newAdminAuth(t *testing.T, h *core.Hass) (*auth.Manager, string) {
	t.Helper()
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	u, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	clientID := "http://test"
	rt, err := am.CreateRefreshToken(u, auth.RefreshTokenCreate{ClientID: &clientID})
	if err != nil {
		t.Fatalf("CreateRefreshToken: %v", err)
	}
	tok, err := am.CreateAccessToken(rt, nil)
	if err != nil {
		t.Fatalf("CreateAccessToken: %v", err)
	}
	return am, tok
}

func TestRESTViews(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, loc)
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: &stubClock{t: now}})
	h.SetTimeZone(loc)
	am, tok := newAdminAuth(t, h)
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})

	RegisterAPI(m, srv, nil, nil)
	comp := Setup(m)

	desc := "Quarterly review"
	ev := Event{
		Start:       time.Date(2026, 6, 15, 9, 30, 0, 0, loc),
		End:         time.Date(2026, 6, 15, 11, 0, 0, 0, loc),
		Summary:     "Q2 Review",
		Description: &desc,
	}
	cal := newFakeCal("Work", FeatureCreateEvent|FeatureDeleteEvent|FeatureUpdateEvent, []Event{ev})
	if err := comp.AddEntities(context.Background(), []entity.Entity{cal}, false); err != nil {
		t.Fatalf("add entity: %v", err)
	}

	doGet := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// GET /api/calendars
	rec := doGet("/api/calendars")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/calendars status=%d body=%s", rec.Code, rec.Body.String())
	}
	var list []map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(list) != 1 || list[0]["entity_id"] != "calendar.work" || list[0]["name"] != "Work" {
		t.Fatalf("unexpected calendars list: %#v", list)
	}

	// GET /api/calendars/calendar.work
	rec = doGet("/api/calendars/calendar.work?start=2026-06-15T00:00:00Z&end=2026-06-16T00:00:00Z")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET events status=%d body=%s", rec.Code, rec.Body.String())
	}
	var evs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &evs); err != nil {
		t.Fatalf("unmarshal events: %v", err)
	}
	if len(evs) != 1 || evs[0]["summary"] != "Q2 Review" {
		t.Fatalf("unexpected events: %#v", evs)
	}

	// Bad request: start > end
	rec = doGet("/api/calendars/calendar.work?start=2026-06-16T00:00:00Z&end=2026-06-15T00:00:00Z")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for start > end, got %d", rec.Code)
	}

	// Bad request: missing entity
	rec = doGet("/api/calendars/calendar.nope?start=2026-06-15T00:00:00Z&end=2026-06-16T00:00:00Z")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown entity, got %d", rec.Code)
	}
}

func TestWSCommands(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, loc)
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: &stubClock{t: now}})
	h.SetTimeZone(loc)
	am, tok := newAdminAuth(t, h)
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: srv, Log: h.Log})
	if err != nil {
		t.Fatalf("wsapi.Setup: %v", err)
	}

	RegisterAPI(m, srv, ws, nil)
	comp := Setup(m)

	cal := newFakeCal("Work", FeatureCreateEvent|FeatureDeleteEvent|FeatureUpdateEvent, []Event{{
		Start:   time.Date(2026, 6, 15, 9, 30, 0, 0, loc),
		End:     time.Date(2026, 6, 15, 11, 0, 0, 0, loc),
		Summary: "Standup",
	}})
	if err := comp.AddEntities(context.Background(), []entity.Entity{cal}, false); err != nil {
		t.Fatalf("add entity: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/websocket"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer func() { _ = c.CloseNow() }()

	readMsg := func() map[string]any {
		t.Helper()
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("unmarshal ws: %v", err)
		}
		return out
	}
	writeMsg := func(v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := c.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatalf("ws write: %v", err)
		}
	}

	// Authenticate
	_ = readMsg() // auth_required
	writeMsg(map[string]any{"type": "auth", "access_token": tok})
	if got := readMsg(); got["type"] != "auth_ok" {
		t.Fatalf("expected auth_ok, got %#v", got)
	}

	// 1. calendar/event/create
	writeMsg(map[string]any{
		"id":        1,
		"type":      "calendar/event/create",
		"entity_id": "calendar.work",
		"event": map[string]any{
			"summary": "WS Created",
			"dtstart": "2026-06-16",
			"dtend":   "2026-06-17",
		},
	})
	if got := readMsg(); got["success"] != true {
		t.Fatalf("create failed: %#v", got)
	}
	if len(cal.created) != 1 || cal.created[0].Summary != "WS Created" {
		t.Fatalf("expected created event, got %#v", cal.created)
	}

	// 2. calendar/event/update
	writeMsg(map[string]any{
		"id":               2,
		"type":             "calendar/event/update",
		"entity_id":        "calendar.work",
		"uid":              "u1",
		"recurrence_id":    "20260616",
		"recurrence_range": "THISANDFUTURE",
		"event": map[string]any{
			"summary": "WS Updated",
			"dtstart": "2026-06-16",
			"dtend":   "2026-06-17",
		},
	})
	if got := readMsg(); got["success"] != true {
		t.Fatalf("update failed: %#v", got)
	}
	if len(cal.updated) != 1 || cal.updated[0] != "u1:WS Updated:20260616:THISANDFUTURE" {
		t.Fatalf("unexpected update call: %#v", cal.updated)
	}

	// 3. calendar/event/delete
	writeMsg(map[string]any{
		"id":        3,
		"type":      "calendar/event/delete",
		"entity_id": "calendar.work",
		"uid":       "u1",
	})
	if got := readMsg(); got["success"] != true {
		t.Fatalf("delete failed: %#v", got)
	}
	if len(cal.deleted) != 1 || cal.deleted[0] != "u1::" {
		t.Fatalf("unexpected delete call: %#v", cal.deleted)
	}

	// 4. calendar/event/subscribe -> result + initial event push
	writeMsg(map[string]any{
		"id":        4,
		"type":      "calendar/event/subscribe",
		"entity_id": "calendar.work",
		"start":     "2026-06-15T00:00:00Z",
		"end":       "2026-06-16T00:00:00Z",
	})
	if got := readMsg(); got["type"] != "result" || got["success"] != true {
		t.Fatalf("subscribe result failed: %#v", got)
	}
	evMsg := readMsg()
	if evMsg["type"] != "event" {
		t.Fatalf("expected initial event push, got %#v", evMsg)
	}
	evData, _ := evMsg["event"].(map[string]any)
	evs, _ := evData["events"].([]any)
	if len(evs) != 1 {
		t.Fatalf("expected 1 pushed event, got %#v", evData)
	}

	// 5. Unsubscribe cleanly
	writeMsg(map[string]any{"id": 5, "type": "unsubscribe_events", "subscription": 4})
	if got := readMsg(); got["success"] != true {
		t.Fatalf("unsubscribe failed: %#v", got)
	}
}

func TestGetEventsMixedTimezone(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, loc)
	h := core.New(core.Options{Clock: &stubClock{t: now.UTC()}})
	h.SetTimeZone(loc)
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	comp := Setup(m)

	cal := newFakeCal("Local", FeatureCreateEvent, []Event{{
		Start:   time.Date(2026, 6, 15, 10, 30, 0, 0, loc),
		End:     time.Date(2026, 6, 15, 10, 45, 0, 0, loc),
		Summary: "Sync",
	}})
	if err := comp.AddEntities(context.Background(), []entity.Entity{cal}, false); err != nil {
		t.Fatalf("add entity: %v", err)
	}

	// Aware start (10:00-07:00) + naive end (11:00 local) must succeed.
	res, err := h.Services.Call(context.Background(), Domain, ServiceGetEvents, pyval.DictOf(
		"entity_id", "calendar.local",
		"start_date_time", "2026-06-15T10:00:00-07:00",
		"end_date_time", "2026-06-15 11:00:00",
	), core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("mixed timezone get_events failed: %v", err)
	}
	calDict, _ := res.DictOK("calendar.local")
	evs := calDict.Value("events").(*pyval.List)
	if len(evs.Items) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs.Items))
	}
}

func TestRRuleValidation(t *testing.T) {
	for _, good := range []string{
		"FREQ=DAILY;COUNT=5",
		"FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE,FR",
		"FREQ=MONTHLY;BYDAY=-1FR;UNTIL=20261231T235959Z",
		"FREQ=YEARLY;BYMONTH=6;BYMONTHDAY=15",
	} {
		if err := ValidateRRule(good); err != nil {
			t.Errorf("ValidateRRule(%q) unexpected error: %v", good, err)
		}
	}
	for _, bad := range []string{
		"",
		"INTERVAL=2",
		"FREQ=HOURLY",
		"FREQ=DAILY;COUNT=2;UNTIL=20261231",
		"FREQ=WEEKLY;BYDAY=XX",
	} {
		if err := ValidateRRule(bad); err == nil {
			t.Errorf("ValidateRRule(%q) expected error", bad)
		}
	}
}

func TestCalendarTriggerFires(t *testing.T) {
	loc := time.UTC
	now := time.Now().UTC()
	h := core.New(core.Options{})
	h.SetTimeZone(loc)
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	comp := Setup(m)

	// Event starts 60ms from now; with offset=0 the trigger should fire promptly.
	cal := newFakeCal("Home", FeatureCreateEvent, []Event{{
		Start:   now.Add(60 * time.Millisecond),
		End:     now.Add(10 * time.Minute),
		Summary: "Alert",
	}})
	if err := comp.AddEntities(context.Background(), []entity.Entity{cal}, false); err != nil {
		t.Fatalf("add entity: %v", err)
	}

	env := &trigger.Env{
		Hass: h,
		CV:   func() *cv.V { return cv.New(template.NewHAEnv()) },
	}
	RegisterTrigger(env, m)

	fired := make(chan *pyval.Dict, 1)
	cfg := pyval.DictOf(
		"platform", "calendar",
		"entity_id", "calendar.home",
		"event", "start",
	)
	unsub, err := env.AttachConfig(cfg, func(vars *pyval.Dict, _ *core.Context) {
		select {
		case fired <- vars:
		default:
		}
	}, &trigger.Info{
		Domain: "automation",
		Name:   "test",
		Data:   pyval.DictOf("id", "0", "idx", "0"),
	})
	if err != nil {
		t.Fatalf("AttachConfig legacy calendar trigger: %v", err)
	}
	defer unsub()

	select {
	case vars := <-fired:
		trig, _ := vars.DictOK("trigger")
		if eid, _ := trig.StrOK("entity_id"); eid != "calendar.home" {
			t.Fatalf("expected entity_id=calendar.home, got %q", eid)
		}
		if evType, _ := trig.StrOK("event"); evType != "start" {
			t.Fatalf("expected event=start, got %q", evType)
		}
		ce, _ := trig.DictOK("calendar_event")
		if sum, _ := ce.StrOK("summary"); sum != "Alert" {
			t.Fatalf("expected calendar_event.summary=Alert, got %q", sum)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for calendar trigger to fire")
	}

	// New-style trigger: calendar.event_started with offset_type: before
	cfg2 := pyval.DictOf(
		"platform", "calendar.event_started",
		"target", pyval.DictOf("entity_id", "calendar.home"),
		"options", pyval.DictOf("offset", "00:10:00", "offset_type", "before"),
	)
	unsub2, err := env.AttachConfig(cfg2, func(*pyval.Dict, *core.Context) {}, &trigger.Info{
		Domain: "automation",
		Name:   "test2",
		Data:   pyval.DictOf("id", "1", "idx", "1"),
	})
	if err != nil {
		t.Fatalf("AttachConfig calendar.event_started: %v", err)
	}
	unsub2()
}
