package group

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	er "github.com/gonzalop/hago/internal/registry"
)

func newTestEnv(t *testing.T) (*core.Hass, *entity.Manager) {
	t.Helper()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h := core.New(core.Options{
		Clock:     core.NewManualClock(now),
		ConfigDir: t.TempDir(),
	})
	h.Start()
	reg := er.New(h, er.Options{})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{})
	return h, m
}

func addGroupEntity(t *testing.T, m *entity.Manager, domain string, e entity.Entity) {
	t.Helper()
	p := m.NewPlatform(domain, Domain, entity.PlatformOptions{})
	if err := p.AddEntities(context.Background(), []entity.Entity{e}, false, nil); err != nil {
		t.Fatal(err)
	}
}

func TestEventGroup(t *testing.T) {
	h, m := newTestEnv(t)
	event.Setup(m)

	h.States.Set("event.a", "2026-06-01T11:00:00+00:00", pyval.DictOf(
		event.AttrEventTypes, pyval.NewList("press", "double"),
		event.AttrEventType, "press",
	), core.SetOptions{})
	h.States.Set("event.b", entity.StateUnavailable, pyval.DictOf(
		event.AttrEventTypes, pyval.NewList("double", "hold"),
	), core.SetOptions{})

	g := newEventGroup(h, new("uid_event"), "Buttons", []string{"event.a", "event.b"})
	addGroupEntity(t, m, event.Domain, g)

	st := h.States.Get("event.buttons")
	if st == nil {
		t.Fatal("event.buttons state missing")
	}
	if st.State != entity.StateUnknown {
		t.Fatalf("initial state = %q, want unknown", st.State)
	}
	gotTypes := pyval.Strings(mustAttr(t, st, event.AttrEventTypes))
	if want := []string{"double", "hold", "press"}; !slices.Equal(gotTypes, want) {
		t.Fatalf("event_types = %v, want %v", gotTypes, want)
	}

	// Re-fire when event.a transitions from valid timestamp to new timestamp.
	h.States.Set("event.a", "2026-06-01T12:00:01+00:00", pyval.DictOf(
		event.AttrEventTypes, pyval.NewList("press", "double"),
		event.AttrEventType, "double",
		"press_count", int64(2),
		"device_class", "button",
		"friendly_name", "Button A",
	), core.SetOptions{})

	st = h.States.Get("event.buttons")
	if st.State == entity.StateUnknown || st.State == entity.StateUnavailable {
		t.Fatalf("state after event = %q, want timestamp", st.State)
	}
	if got := mustAttr(t, st, event.AttrEventType); got != "double" {
		t.Fatalf("event_type = %v, want double", got)
	}
	if got := mustAttr(t, st, "press_count"); got != int64(2) {
		t.Fatalf("press_count = %v, want 2", got)
	}
	if _, ok := st.Attributes.GetStr("device_class"); ok {
		t.Fatalf("device_class should not propagate")
	}

	// Transition from unavailable should NOT re-fire.
	prevState := st.State
	h.States.Set("event.b", "2026-06-01T12:00:02+00:00", pyval.DictOf(
		event.AttrEventTypes, pyval.NewList("double", "hold"),
		event.AttrEventType, "hold",
	), core.SetOptions{})
	st = h.States.Get("event.buttons")
	if st.State != prevState {
		t.Fatalf("transition from unavailable re-fired: %q != %q", st.State, prevState)
	}
	if got := mustAttr(t, st, event.AttrEventType); got != "double" {
		t.Fatalf("event_type changed to %v after unavailable transition", got)
	}
}

func TestFanGroup(t *testing.T) {
	h, m := newTestEnv(t)
	fan.Setup(m)

	var calls []struct {
		service string
		ids     []string
		data    *pyval.Dict
	}
	regRec := func(svc string) {
		h.Services.Register(fan.Domain, svc, &core.Service{Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			rawIDs, _ := call.Data.GetStr("entity_id")
			calls = append(calls, struct {
				service string
				ids     []string
				data    *pyval.Dict
			}{service: svc, ids: pyval.Strings(rawIDs), data: call.Data.Copy()})
			return nil, nil
		}})
	}
	for _, svc := range []string{entity.ServiceTurnOn, entity.ServiceTurnOff, fan.ServiceSetPercentage, fan.ServiceOscillate, fan.ServiceSetDirection} {
		regRec(svc)
	}

	h.States.Set("fan.a", entity.StateOn, pyval.DictOf(
		"supported_features", fan.FeatureSetSpeed|fan.FeatureOscillate|fan.FeatureTurnOn|fan.FeatureTurnOff,
		fan.AttrPercentage, int64(50),
		fan.AttrPercentageStep, 25.0,
		fan.AttrOscillating, true,
	), core.SetOptions{})
	h.States.Set("fan.b", entity.StateOff, pyval.DictOf(
		"supported_features", fan.FeatureSetSpeed|fan.FeatureDirection|fan.FeatureTurnOff,
		fan.AttrPercentage, int64(0),
		fan.AttrPercentageStep, 25.0,
		fan.AttrDirection, fan.DirectionReverse,
		"assumed_state", true,
	), core.SetOptions{})

	g := newFanGroup(h, new("uid_fan"), "Room Fans", []string{"fan.a", "fan.b"})
	addGroupEntity(t, m, fan.Domain, g)

	st := h.States.Get("fan.room_fans")
	if st == nil || st.State != entity.StateOn {
		t.Fatalf("fan group state = %v, want on", st)
	}
	if got := mustAttr(t, st, fan.AttrPercentage); got != int64(25) {
		t.Fatalf("percentage = %v, want 25", got)
	}
	if got := mustAttr(t, st, fan.AttrPercentageStep); got != 25.0 {
		t.Fatalf("percentage_step = %v, want 25.0", got)
	}
	if got := mustAttr(t, st, fan.AttrOscillating); got != true {
		t.Fatalf("oscillating = %v, want true", got)
	}
	if got := mustAttr(t, st, fan.AttrDirection); got != fan.DirectionReverse {
		t.Fatalf("direction = %v, want reverse", got)
	}
	if got := mustAttr(t, st, "assumed_state"); got != true {
		t.Fatalf("assumed_state = %v, want true", got)
	}
	wantSF := fan.FeatureSetSpeed | fan.FeatureOscillate | fan.FeatureDirection | fan.FeatureTurnOn | fan.FeatureTurnOff
	if got := mustAttr(t, st, "supported_features"); got != wantSF {
		t.Fatalf("supported_features = %v, want %v", got, wantSF)
	}

	// SetPercentage(0) calls turn_off then set_percentage(0).
	ctx := context.Background()
	if err := g.SetPercentage(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].service != entity.ServiceTurnOff || calls[1].service != fan.ServiceSetPercentage {
		t.Fatalf("SetPercentage(0) calls = %+v", calls)
	}
	if !slices.Equal(calls[0].ids, []string{"fan.a", "fan.b"}) {
		t.Fatalf("turn_off ids = %v", calls[0].ids)
	}
	if pct, _ := calls[1].data.GetStr(fan.AttrPercentage); pct != int64(0) {
		t.Fatalf("set_percentage arg = %v, want 0", pct)
	}

	// TurnOn without percentage only targets members with FeatureTurnOn.
	calls = nil
	if err := g.TurnOn(ctx, pyval.NewDict()); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].service != entity.ServiceTurnOn || !slices.Equal(calls[0].ids, []string{"fan.a"}) {
		t.Fatalf("TurnOn calls = %+v", calls)
	}

	// TurnOn with percentage delegates to SetPercentage.
	calls = nil
	if err := g.TurnOn(ctx, pyval.DictOf(fan.AttrPercentage, int64(75))); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].service != fan.ServiceSetPercentage || !slices.Equal(calls[0].ids, []string{"fan.a", "fan.b"}) {
		t.Fatalf("TurnOn(75) calls = %+v", calls)
	}

	// Unequal percentage_step falls back to speed_count 100 (percentage_step 1.0).
	h.States.Set("fan.b", entity.StateOff, pyval.DictOf(
		"supported_features", fan.FeatureSetSpeed,
		fan.AttrPercentage, int64(0),
		fan.AttrPercentageStep, 50.0,
	), core.SetOptions{})
	st = h.States.Get("fan.room_fans")
	if got := mustAttr(t, st, fan.AttrPercentageStep); got != 1.0 {
		t.Fatalf("unequal step percentage_step = %v, want 1.0", got)
	}
}

type stubLock struct {
	lock.Entity
	locked   int
	unlocked int
	opened   int
}

func (l *stubLock) Lock(context.Context, *pyval.Dict) error   { l.locked++; return nil }
func (l *stubLock) Unlock(context.Context, *pyval.Dict) error { l.unlocked++; return nil }
func (l *stubLock) Open(context.Context, *pyval.Dict) error   { l.opened++; return nil }

func TestLockGroup(t *testing.T) {
	h, m := newTestEnv(t)
	lock.Setup(m)

	p := m.NewPlatform(lock.Domain, "test", entity.PlatformOptions{})
	la := &stubLock{}
	la.Attr.Name = entity.Set(new("Front"))
	la.AttrIsLocked = new(true)
	sfOpen := lock.FeatureOpen
	la.Attr.SupportedFeatures = &sfOpen
	lb := &stubLock{}
	lb.Attr.Name = entity.Set(new("Back"))
	lb.AttrIsLocked = new(true)
	if err := p.AddEntities(context.Background(), []entity.Entity{la, lb}, false, nil); err != nil {
		t.Fatal(err)
	}

	g := newLockGroup(h, new("uid_lock"), "All Locks", []string{"lock.front", "lock.back"})
	addGroupEntity(t, m, lock.Domain, g)

	st := h.States.Get("lock.all_locks")
	if st == nil || st.State != lock.StateLocked {
		t.Fatalf("lock group state = %v, want locked", st)
	}

	// Unlock one member -> group becomes unlocked.
	h.States.Set("lock.back", lock.StateUnlocked, nil, core.SetOptions{})
	if got := h.States.Get("lock.all_locks").State; got != lock.StateUnlocked {
		t.Fatalf("state with one unlocked = %q, want unlocked", got)
	}

	// Jammed takes precedence.
	h.States.Set("lock.back", lock.StateJammed, nil, core.SetOptions{})
	if got := h.States.Get("lock.all_locks").State; got != lock.StateJammed {
		t.Fatalf("state with jammed = %q, want jammed", got)
	}

	// Calling lock.lock on the group expands via entity.GenericGroup to both members.
	ctx := context.Background()
	if _, err := h.Services.Call(ctx, lock.Domain, lock.ServiceLock, pyval.DictOf("entity_id", "lock.all_locks"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	if la.locked != 1 || lb.locked != 1 {
		t.Fatalf("lock calls: front=%d back=%d, want 1 each", la.locked, lb.locked)
	}

	// Calling lock.unlock on the group expands to both members.
	if _, err := h.Services.Call(ctx, lock.Domain, lock.ServiceUnlock, pyval.DictOf("entity_id", "lock.all_locks"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	if la.unlocked != 1 || lb.unlocked != 1 {
		t.Fatalf("unlock calls: front=%d back=%d, want 1 each", la.unlocked, lb.unlocked)
	}
}

func TestNotifyGroup(t *testing.T) {
	h, m := newTestEnv(t)
	notify.Setup(m)

	var lastCall *pyval.Dict
	h.Services.Register(notify.Domain, notify.ServiceSendMessage, &core.Service{Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
		lastCall = call.Data.Copy()
		return nil, nil
	}})

	h.States.Set("notify.a", "2026-06-01T11:00:00+00:00", pyval.DictOf("supported_features", notify.FeatureTitle), core.SetOptions{})
	h.States.Set("notify.b", "2026-06-01T11:00:00+00:00", pyval.DictOf("supported_features", notify.FeatureTitle), core.SetOptions{})

	g := newNotifyGroup(h, new("uid_notify"), "Alerts", []string{"notify.a", "notify.b"})
	addGroupEntity(t, m, notify.Domain, g)

	st := h.States.Get("notify.alerts")
	if st == nil || st.State == entity.StateUnavailable {
		t.Fatalf("notify group state = %v, want available", st)
	}
	if got := mustAttr(t, st, "supported_features"); got != notify.FeatureTitle {
		t.Fatalf("supported_features = %v, want FeatureTitle", got)
	}

	title := "Hi"
	if err := g.SendMessage(context.Background(), "hello", &title); err != nil {
		t.Fatal(err)
	}
	if got, _ := lastCall.GetStr(notify.AttrTitle); got != "Hi" {
		t.Fatalf("forwarded title = %v, want Hi", got)
	}

	// Drop FeatureTitle on one member -> group drops FeatureTitle and omits title.
	h.States.Set("notify.b", "2026-06-01T11:01:00+00:00", pyval.DictOf("supported_features", int64(0)), core.SetOptions{})
	st = h.States.Get("notify.alerts")
	if got := mustAttr(t, st, "supported_features"); got != int64(0) {
		t.Fatalf("supported_features after drop = %v, want 0", got)
	}
	lastCall = nil
	if err := g.SendMessage(context.Background(), "hello", &title); err != nil {
		t.Fatal(err)
	}
	if _, ok := lastCall.GetStr(notify.AttrTitle); ok {
		t.Fatalf("title should not be forwarded when unsupported: %v", lastCall)
	}
}

func TestValveGroup(t *testing.T) {
	h, m := newTestEnv(t)
	valve.Setup(m)

	var calls []struct {
		service string
		ids     []string
		data    *pyval.Dict
	}
	for _, svc := range []string{valve.ServiceOpen, valve.ServiceClose, valve.ServiceSetPosition, valve.ServiceStop} {
		h.Services.Register(valve.Domain, svc, &core.Service{Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			rawIDs, _ := call.Data.GetStr("entity_id")
			calls = append(calls, struct {
				service string
				ids     []string
				data    *pyval.Dict
			}{service: svc, ids: pyval.Strings(rawIDs), data: call.Data.Copy()})
			return nil, nil
		}})
	}

	h.States.Set("valve.pos", valve.StateOpen, pyval.DictOf(
		"supported_features", valve.FeatureOpen|valve.FeatureClose|valve.FeatureSetPosition|valve.FeatureStop,
		valve.AttrCurrentPosition, int64(80),
	), core.SetOptions{})
	h.States.Set("valve.bin", valve.StateClosed, pyval.DictOf(
		"supported_features", valve.FeatureOpen|valve.FeatureClose,
	), core.SetOptions{})

	g := newValveGroup(h, new("uid_valve"), "Water Valves", []string{"valve.pos", "valve.bin"})
	addGroupEntity(t, m, valve.Domain, g)

	st := h.States.Get("valve.water_valves")
	if st == nil || st.State != valve.StateOpen {
		t.Fatalf("valve group state = %v, want open", st)
	}
	if got := mustAttr(t, st, valve.AttrCurrentPosition); got != int64(80) {
		t.Fatalf("current_position = %v, want 80", got)
	}

	// valve.Open on the group must invoke HandleOpenValve -> valve.open_valve
	// for both open/close members, NOT set_valve_position(100) for only valve.pos.
	ctx := context.Background()
	if err := valve.Open(ctx, g); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].service != valve.ServiceOpen || !slices.Equal(calls[0].ids, []string{"valve.bin", "valve.pos"}) {
		t.Fatalf("valve.Open calls = %+v", calls)
	}

	calls = nil
	if err := valve.Close(ctx, g); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].service != valve.ServiceClose || !slices.Equal(calls[0].ids, []string{"valve.bin", "valve.pos"}) {
		t.Fatalf("valve.Close calls = %+v", calls)
	}

	calls = nil
	if err := valve.SetPosition(ctx, g, 40); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].service != valve.ServiceSetPosition || !slices.Equal(calls[0].ids, []string{"valve.pos"}) {
		t.Fatalf("valve.SetPosition calls = %+v", calls)
	}

	calls = nil
	if err := valve.Stop(ctx, g); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].service != valve.ServiceStop || !slices.Equal(calls[0].ids, []string{"valve.pos"}) {
		t.Fatalf("valve.Stop calls = %+v", calls)
	}
}

func mustAttr(t *testing.T, st *core.State, key string) any {
	t.Helper()
	v, ok := st.Attributes.GetStr(key)
	if !ok {
		t.Fatalf("%s missing attribute %q (attrs=%v)", st.EntityID, key, st.Attributes)
	}
	return v
}
