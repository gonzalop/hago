package core

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/gonzalop/hago/internal/pyval"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestHass() (*Hass, *fakeClock) {
	clk := &fakeClock{t: time.Date(2026, 6, 15, 12, 34, 56, 789012000, time.UTC)}
	return New(Options{Clock: clk}), clk
}

func TestBusNestedEventsAreQueued(t *testing.T) {
	h, _ := newTestHass()
	var order []string
	_, _ = h.Bus.Listen("a", func(_ *Event) {
		order = append(order, "a1")
		_ = h.Bus.Fire("b", nil, "", nil)
		order = append(order, "a1-after-fire")
	}, nil)
	_, _ = h.Bus.Listen("a", func(*Event) { order = append(order, "a2") }, nil)
	_, _ = h.Bus.Listen("b", func(*Event) { order = append(order, "b") }, nil)
	_ = h.Bus.Fire("a", nil, "", nil)
	want := "a1,a1-after-fire,a2,b"
	if got := strings.Join(order, ","); got != want {
		t.Errorf("order %s, want %s", got, want)
	}
}

func TestBusMatchAllAndOnce(t *testing.T) {
	h, _ := newTestHass()
	var all []string
	_, _ = h.Bus.Listen(MatchAll, func(e *Event) { all = append(all, e.Type) }, nil)
	once := 0
	h.Bus.ListenOnce("x", func(*Event) { once++ })
	_ = h.Bus.Fire("x", nil, "", nil)
	_ = h.Bus.Fire("x", nil, "", nil)
	_ = h.Bus.Fire(EventHomeAssistantClose, nil, "", nil)
	if once != 1 {
		t.Errorf("once listener ran %d times", once)
	}
	if strings.Join(all, ",") != "x,x" {
		t.Errorf("match-all saw %v (close must be excluded)", all)
	}
	if _, err := h.Bus.Listen(EventStateReported, func(*Event) {}, nil); err == nil {
		t.Error("state_reported without filter accepted")
	}
	if err := h.Bus.Fire(strings.Repeat("x", 65), nil, "", nil); err == nil {
		t.Error("long event type accepted")
	}
}

func TestBusRemoveAndPanics(t *testing.T) {
	h, _ := newTestHass()
	n := 0
	remove, _ := h.Bus.Listen("x", func(*Event) { n++ }, nil)
	_, _ = h.Bus.Listen("x", func(*Event) { panic("boom") }, nil)
	_ = h.Bus.Fire("x", nil, "", nil)
	remove()
	remove()
	_ = h.Bus.Fire("x", nil, "", nil)
	if n != 1 {
		t.Errorf("listener ran %d times", n)
	}
	if h.Bus.ListenerCounts()["x"] != 1 {
		t.Errorf("counts %v", h.Bus.ListenerCounts())
	}
}

func TestStateMachineSemantics(t *testing.T) {
	h, clk := newTestHass()
	var changed, reported []*Event
	_, _ = h.Bus.Listen(EventStateChanged, func(e *Event) { changed = append(changed, e) }, nil)
	_, _ = h.Bus.Listen(EventStateReported, func(e *Event) { reported = append(reported, e) }, func(*pyval.Dict) bool { return true })

	attrs := pyval.DictOf("friendly_name", "Lamp")
	if err := h.States.Set("Light.Lamp", "on", attrs, SetOptions{}); err != nil {
		t.Fatal(err)
	}
	s1 := h.States.Get("light.lamp")
	if s1 == nil || h.States.Get("LIGHT.LAMP") != s1 || s1.Name() != "Lamp" {
		t.Fatalf("get: %+v", s1)
	}
	t0 := clk.Now()

	clk.Advance(time.Second)
	_ = h.States.Set("light.lamp", "on", pyval.DictOf("friendly_name", "Lamp"), SetOptions{})
	if len(changed) != 1 || len(reported) != 1 {
		t.Fatalf("same write: changed %d reported %d", len(changed), len(reported))
	}
	if h.States.Get("light.lamp") != s1 || !s1.LastReported().Equal(t0.Add(time.Second)) || !s1.LastUpdated.Equal(t0) {
		t.Error("same write must only bump last_reported")
	}

	clk.Advance(time.Second)
	_ = h.States.Set("light.lamp", "on", pyval.DictOf("friendly_name", "Lamp", "brightness", int64(3)), SetOptions{})
	s2 := h.States.Get("light.lamp")
	if !s2.LastChanged.Equal(t0) || !s2.LastUpdated.Equal(t0.Add(2*time.Second)) {
		t.Errorf("attr change: lc %v lu %v", s2.LastChanged, s2.LastUpdated)
	}

	clk.Advance(time.Second)
	_ = h.States.Set("light.lamp", "on", s2.Attributes, SetOptions{ForceUpdate: true})
	s3 := h.States.Get("light.lamp")
	if s3 == s2 || !s3.LastChanged.Equal(t0.Add(3*time.Second)) || s3.Attributes != s2.Attributes {
		t.Error("force_update must create a new state and keep the attribute object")
	}
	if len(changed) != 3 {
		t.Fatalf("changed %d", len(changed))
	}
	if old, _ := changed[2].Data.GetStr("old_state"); old == nil || old.(*State).State != s2.State || old.(*State).Context.ID != s2.Context.ID || old.(*State).Attributes != s2.Attributes {
		t.Error("old_state")
	}

	if err := h.States.Set("light.lamp", strings.Repeat("x", 256), nil, SetOptions{}); err == nil {
		t.Error("long state accepted")
	}
	if err := h.States.Set("bad", "on", nil, SetOptions{}); err == nil {
		t.Error("bad entity id accepted")
	}
	if !h.States.Remove("light.lamp", nil) || h.States.Remove("light.lamp", nil) {
		t.Error("remove")
	}
	if n, _ := changed[len(changed)-1].Data.GetStr("new_state"); n != nil {
		t.Error("remove must fire new_state None")
	}
	if err := h.States.Reserve("light.x"); err != nil || h.States.Available("light.x") || h.States.Reserve("light.x") == nil {
		t.Error("reserve")
	}
}

func TestStateJSONMatchesHA(t *testing.T) {
	ts := time.Date(2026, 6, 15, 12, 34, 56, 789012000, time.UTC)
	s, _ := NewState("sensor.t", "12", pyval.DictOf("unit_of_measurement", "°C", "v", 1.0),
		time.Time{}, time.Time{}, time.Time{}, &Context{ID: "01KV5ME84N0000000000000001"}, ts)
	b, _ := s.JSON()
	want := `{"entity_id":"sensor.t","state":"12","attributes":{"unit_of_measurement":"°C","v":1.0},` +
		`"last_changed":"2026-06-15T12:34:56.789012+00:00","last_reported":"2026-06-15T12:34:56.789012+00:00",` +
		`"last_updated":"2026-06-15T12:34:56.789012+00:00","context":{"id":"01KV5ME84N0000000000000001","parent_id":null,"user_id":null}}`
	if string(b) != want {
		t.Errorf("JSON\n got %s\nwant %s", b, want)
	}
	c, _ := pyval.Orjson(s.CompressedState())
	if want := `{"s":"12","a":{"unit_of_measurement":"°C","v":1.0},"c":"01KV5ME84N0000000000000001","lc":1781526896.789012}`; string(c) != want {
		t.Errorf("compressed\n got %s\nwant %s", c, want)
	}
}

func TestServices(t *testing.T) {
	h, _ := newTestHass()
	var calls []*ServiceCall
	var events []string
	_, _ = h.Bus.Listen(MatchAll, func(e *Event) { events = append(events, e.Type) }, nil)
	h.Services.Register("Test", "Echo", &Service{
		SupportsResponse: ResponseOptional,
		Handler: func(_ context.Context, c *ServiceCall) (*pyval.Dict, error) {
			calls = append(calls, c)
			return pyval.DictOf("echo", c.Data), nil
		},
	})
	h.Services.Register("test", "only", &Service{SupportsResponse: ResponseOnly,
		Handler: func(context.Context, *ServiceCall) (*pyval.Dict, error) { return nil, nil }})
	ctx := context.Background()
	resp, err := h.Services.Call(ctx, "test", "echo", pyval.DictOf("a", int64(1)), CallOptions{Blocking: true, ReturnResponse: true,
		Target: pyval.DictOf("entity_id", "light.x")})
	if err != nil || pyval.Repr(resp) != "{'echo': {'a': 1, 'entity_id': 'light.x'}}" {
		t.Errorf("call: %s %v", pyval.Repr(resp), err)
	}
	errs := map[string]error{}
	_, errs["missing"] = h.Services.Call(ctx, "test", "nope", nil, CallOptions{Blocking: true})
	_, errs["nonblocking"] = h.Services.Call(ctx, "test", "echo", nil, CallOptions{ReturnResponse: true})
	_, errs["only"] = h.Services.Call(ctx, "test", "only", nil, CallOptions{Blocking: true})
	want := map[string]string{
		"missing":     "Action test.nope not found",
		"nonblocking": "A non-blocking action call with argument blocking=False can't be used together with argument return_response=True",
		"only":        "The action requires responses and must be called with return_response=True",
	}
	for k, w := range want {
		if errs[k] == nil || errs[k].Error() != w {
			t.Errorf("%s: %v, want %s", k, errs[k], w)
		}
	}
	if !errors.Is(errs["missing"], ErrServiceNotFound) {
		t.Error("errors.Is ServiceNotFound")
	}
	if fmt.Sprint(events) != "[service_registered service_registered call_service]" {
		t.Errorf("events %v", events)
	}
}

func TestLifecycle(t *testing.T) {
	h, _ := newTestHass()
	var seq []string
	_, _ = h.Bus.Listen(MatchAll, func(e *Event) { seq = append(seq, e.Type+":"+string(h.State())) }, nil)
	_, _ = h.Bus.Listen(EventHomeAssistantClose, func(e *Event) { seq = append(seq, e.Type) }, nil)
	h.OnFinalWrite(func(context.Context) { seq = append(seq, "hook:"+string(h.State())) })
	h.Start()
	h.Stop(context.Background())
	want := "homeassistant_start:STARTING homeassistant_started:RUNNING homeassistant_stop:STOPPING " +
		"homeassistant_final_write:FINAL_WRITE hook:FINAL_WRITE homeassistant_close"
	if got := strings.Join(seq, " "); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	if h.State() != StateStopped {
		t.Error(h.State())
	}
}

// Concurrent writers: every state_changed event must arrive in the order
// of the writes, so old_state always equals the previous new_state.
func TestConcurrentWritesKeepEventOrder(t *testing.T) {
	h := New(Options{})
	const writers, writes = 8, 500
	var mu sync.Mutex
	last := map[string]*State{}
	bad := 0
	_, _ = h.Bus.Listen(EventStateChanged, func(e *Event) {
		id, _ := e.Data.GetStr("entity_id")
		oldV, _ := e.Data.GetStr("old_state")
		newV, _ := e.Data.GetStr("new_state")
		mu.Lock()
		defer mu.Unlock()
		prev := last[id.(string)]
		oldSt, _ := oldV.(*State)
		if (prev == nil && oldSt != nil) || (prev != nil && (oldSt == nil || oldSt.State != prev.State || oldSt.Context.ID != prev.Context.ID)) {
			bad++
		}
		last[id.(string)] = newV.(*State)
	}, nil)
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range writes {
				_ = h.States.Set(fmt.Sprintf("sensor.s%d", i%4), fmt.Sprintf("%d-%d", w, i), nil, SetOptions{})
			}
		})
	}
	wg.Wait()
	_ = h.Bus.Fire("flush", nil, "", nil)
	if bad != 0 {
		t.Errorf("%d out-of-order state_changed events", bad)
	}
	for id, s := range last {
		if h.States.Get(id) != s {
			t.Errorf("%s: last event state is not the current state", id)
		}
	}
}

func TestStateExpireBreaksOriginChain(t *testing.T) {
	h := New(Options{})
	var firstState weak.Pointer[State]
	var firstEvent weak.Pointer[Event]
	unsub, _ := h.Bus.Listen(EventStateChanged, func(ev *Event) {
		if firstEvent == (weak.Pointer[Event]{}) {
			firstEvent = weak.Make(ev)
		}
	}, nil)
	defer unsub()

	ctx0 := NewContext("user-1", "parent-1")
	_ = h.States.Set("sensor.x", "0", pyval.DictOf("k", 0), SetOptions{Context: ctx0})
	firstState = weak.Make(h.States.Get("sensor.x"))

	_ = h.States.Set("sensor.x", "1", pyval.DictOf("k", 1), SetOptions{})
	cur := h.States.Get("sensor.x")
	orig := cur.Context.OriginEvent()
	if orig == nil {
		t.Fatal("current state context has nil OriginEvent")
	}
	oldV, _ := orig.Data.GetStr("old_state")
	oldSt, ok := oldV.(*State)
	if !ok || oldSt == nil {
		t.Fatalf("old_state = %T, want *State", oldV)
	}
	if oldSt.Context.ID != ctx0.ID || oldSt.Context.UserID != "user-1" || oldSt.Context.ParentID != "parent-1" {
		t.Fatalf("expired old_state lost context metadata: %+v", oldSt.Context)
	}
	if oldSt.Context.OriginEvent() != nil {
		t.Fatal("expired old_state.Context.OriginEvent() != nil; chains previous events")
	}

	// Write a few more states so neither cur nor orig references the first state/event.
	for i := 2; i < 6; i++ {
		_ = h.States.Set("sensor.x", fmt.Sprintf("%d", i), pyval.DictOf("k", i), SetOptions{})
	}
	// Drop local references to ctx0/cur/orig/oldSt before GC.
	ctx0, cur, orig, oldSt = nil, nil, nil, nil
	runtime.KeepAlive(ctx0)
	for range 5 {
		runtime.GC()
	}
	if firstState.Value() != nil {
		t.Error("first state was not garbage collected; StateMachine is retaining old states")
	}
	if firstEvent.Value() != nil {
		t.Error("first state_changed event was not garbage collected; Context.origin chain leaked")
	}
}
