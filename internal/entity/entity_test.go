package entity

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

// polled is an entity with an Update that counts calls.
type polled struct {
	Base
	updates atomic.Int32
	fail    bool
	block   chan struct{}
}

func (p *polled) Update(ctx context.Context) error {
	p.updates.Add(1)
	if p.block != nil {
		select {
		case <-p.block:
		case <-ctx.Done():
		}
	}
	if p.fail {
		return errors.New("boom")
	}
	p.Attr.State = int64(p.updates.Load())
	return nil
}

func state(t *testing.T, h *core.Hass, id string) string {
	t.Helper()
	s := h.States.Get(id)
	if s == nil {
		return "<none>"
	}
	return s.State
}

func TestPolling(t *testing.T) {
	e := newEnv(t, nil)
	p := e.m.NewPlatform("sensor", "demo", PlatformOptions{ScanInterval: 30 * time.Second})
	ent := &polled{}
	ent.Attr.Name = Str("Poll")
	push := &goldenEntity{}
	push.Attr.Name = Str("Push")
	push.Attr.ShouldPoll = Set(false)
	if err := p.AddEntities(context.Background(), []Entity{ent, push}, true, nil); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e.hass, "sensor.poll"); got != "1" {
		t.Fatalf("after update_before_add: %s", got)
	}
	e.clock.Advance(30 * time.Second)
	waitFor(t, func() bool { return state(t, e.hass, "sensor.poll") == "2" })
	if n := ent.updates.Load(); n != 2 {
		t.Fatalf("updates = %d", n)
	}
	p.RemoveEntity(context.Background(), "sensor.poll")
	e.clock.Advance(30 * time.Second)
	time.Sleep(10 * time.Millisecond)
	if n := ent.updates.Load(); n != 2 {
		t.Fatalf("polled after removal: %d", n)
	}
	p.mu.Lock()
	polling := p.pollCancel != nil
	p.mu.Unlock()
	if polling {
		t.Fatal("polling not stopped when no polled entity remains")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestUpdateBeforeAddFailureRejects(t *testing.T) {
	e := newEnv(t, nil)
	p := e.m.NewPlatform("sensor", "demo", PlatformOptions{})
	ent := &polled{fail: true}
	ent.Attr.Name = Str("Bad")
	_ = p.AddEntities(context.Background(), []Entity{ent}, true, nil)
	if s := e.hass.States.Get("sensor.bad"); s != nil {
		t.Fatalf("rejected entity has a state: %v", s.State)
	}
	if len(p.Entities()) != 0 || ent.Added() {
		t.Fatal("rejected entity was added")
	}
}

type warnCaptureHandler struct {
	saw atomic.Bool
	sub string
}

func (h *warnCaptureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *warnCaptureHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn && strings.Contains(r.Message, h.sub) {
		h.saw.Store(true)
	}
	return nil
}
func (h *warnCaptureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *warnCaptureHandler) WithGroup(string) slog.Handler      { return h }

func TestOverlappingPollIsSkipped(t *testing.T) {
	e := newEnv(t, nil)
	capHandler := &warnCaptureHandler{sub: "took longer than the scheduled update interval"}
	p := e.m.NewPlatform("sensor", "demo", PlatformOptions{ScanInterval: time.Second})
	p.log = slog.New(capHandler)
	ent := &polled{block: make(chan struct{})}
	ent.Attr.Name = Str("Slow")
	_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
	e.clock.Advance(time.Second)
	waitFor(t, func() bool { return ent.updates.Load() == 1 })
	e.clock.Advance(time.Second) // still updating: skipped with a warning
	waitFor(t, capHandler.saw.Load)
	close(ent.block)
	waitFor(t, func() bool { return state(t, e.hass, "sensor.slow") == "1" })
	if n := ent.updates.Load(); n != 1 {
		t.Fatalf("updates = %d, want 1", n)
	}
}

func TestParallelUpdatesLimit(t *testing.T) {
	e := newEnv(t, nil)
	one := 1
	p := e.m.NewPlatform("sensor", "demo", PlatformOptions{ParallelUpdates: &one})
	var running, peak atomic.Int32
	var ents []Entity
	for range 4 {
		ent := &concurrent{running: &running, peak: &peak}
		ents = append(ents, ent)
	}
	_ = p.AddEntities(context.Background(), ents, true, nil)
	if peak.Load() != 1 {
		t.Fatalf("peak concurrent updates = %d, want 1", peak.Load())
	}
}

type concurrent struct {
	Base
	running, peak *atomic.Int32
}

func (c *concurrent) Update(context.Context) error {
	n := c.running.Add(1)
	for {
		p := c.peak.Load()
		if n <= p || c.peak.CompareAndSwap(p, n) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	c.running.Add(-1)
	return nil
}

// TestConcurrentWrites checks that writes from many goroutines leave the
// latest attributes in the state machine and are race free.
func TestConcurrentWrites(t *testing.T) {
	e := newEnv(t, nil)
	p := e.m.NewPlatform("sensor", "demo", PlatformOptions{})
	ent := &goldenEntity{}
	ent.Attr.Name = Str("Counter")
	ent.Attr.ShouldPoll = Set(false)
	_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
	var wg sync.WaitGroup
	var n atomic.Int64
	for range 8 {
		wg.Go(func() {
			for range 50 {
				Apply(ent, func() { ent.Attr.State = n.Add(1) })
			}
		})
	}
	wg.Wait()
	WriteState(ent)
	if got := state(t, e.hass, "sensor.counter"); got != "400" {
		t.Fatalf("final state %s, want 400", got)
	}
}

// reentrant writes its own state from a listener of its state change.
func TestReentrantWrite(t *testing.T) {
	e := newEnv(t, nil)
	p := e.m.NewPlatform("sensor", "demo", PlatformOptions{})
	ent := &goldenEntity{}
	ent.Attr.Name = Str("Echo")
	ent.Attr.ShouldPoll = Set(false)
	ent.Attr.State = "a"
	_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
	_, _ = e.hass.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Data.Str("entity_id") == "sensor.echo" && state(t, e.hass, "sensor.echo") == "b" {
			Apply(ent, func() { ent.Attr.State = "c" })
		}
	}, nil)
	Apply(ent, func() { ent.Attr.State = "b" })
	if got := state(t, e.hass, "sensor.echo"); got != "c" {
		t.Fatalf("state %s, want c", got)
	}
}

type dcSensor struct{ Base }

func (*dcSensor) DefaultToDeviceClassName() bool { return true }

func TestTranslatedNames(t *testing.T) {
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk})
	ce := &registry.ConfigEntry{EntryID: "e1", Domain: "demo", Title: "Demo"}
	reg := registry.New(h, registry.Options{ConfigEntries: fakeEntries{"e1": ce}, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	h.Start()
	tr := func(_, category, integration string) map[string]string {
		switch category + "/" + integration {
		case "entity/demo":
			return map[string]string{
				"component.demo.entity.sensor.outdoor.name": "Outdoor {where}",
				"component.demo.entity.sensor.broken.name":  "Broken {missing}",
			}
		case "entity_component/sensor":
			return map[string]string{"component.sensor.entity_component.humidity.name": "Humidity"}
		}
		return nil
	}
	m := NewManager(h, reg, Options{Translator: tr})
	p := m.NewPlatform("sensor", "demo", PlatformOptions{ConfigEntry: ce})
	dev := &registry.DeviceInfo{Identifiers: [][2]string{{"demo", "1"}}, Name: Str("Station")}

	a := &goldenEntity{}
	a.Attr.UniqueID = new("a")
	a.Attr.HasEntityName = Set(true)
	a.Attr.TranslationKey = Set(new("outdoor"))
	a.Attr.TranslationPlaceholders = Set(map[string]string{"where": "garden"})
	a.Attr.DeviceInfo = dev

	b := &dcSensor{}
	b.Attr.UniqueID = new("b")
	b.Attr.HasEntityName = Set(true)
	b.Attr.DeviceClass = Set(new("humidity"))
	b.Attr.DeviceInfo = dev

	c := &goldenEntity{}
	c.Attr.UniqueID = new("c")
	c.Attr.HasEntityName = Set(true)
	c.Attr.TranslationKey = Set(new("broken"))
	c.Attr.DeviceInfo = dev

	_ = p.AddEntities(context.Background(), []Entity{a, b, c}, false, nil)
	for id, want := range map[string]string{
		"sensor.station_outdoor_garden": "Station Outdoor garden",
		"sensor.station_humidity":       "Station Humidity",
		"sensor.station_broken_missing": "Station Broken {missing}",
	} {
		s := h.States.Get(id)
		if s == nil {
			t.Errorf("%s missing; have %v", id, h.States.EntityIDs())
			continue
		}
		if fn, _ := s.Attributes.GetStr(AttrFriendlyName); fn != want {
			t.Errorf("%s friendly_name %v, want %q", id, fn, want)
		}
	}
}

func TestRestoredStatesAtStart(t *testing.T) {
	dir := t.TempDir()
	// First run: register an entity and persist the registry.
	{
		clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
		h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
		reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: noTimers}})
		if err := reg.Load(); err != nil {
			t.Fatal(err)
		}
		h.Start()
		m := NewManager(h, reg, Options{Translator: func(string, string, string) map[string]string { return nil }})
		p := m.NewPlatform("sensor", "demo", PlatformOptions{})
		ent := &goldenEntity{}
		ent.Attr.UniqueID = new("u1")
		ent.Attr.Name = Str("Power")
		ent.Attr.UnitOfMeasurement = Set(new("W"))
		ent.Attr.DeviceClass = Set(new("power"))
		ent.Attr.ShouldPoll = Set(false)
		_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
		if err := reg.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	clk := core.NewManualClock(time.Date(2026, 6, 15, 13, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
	reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := NewManager(h, reg, Options{Translator: func(string, string, string) map[string]string { return nil }})
	h.Start()
	s := h.States.Get("sensor.power")
	if s == nil || s.State != StateUnavailable {
		t.Fatalf("restored state %v", s)
	}
	want := `{"restored":true,"device_class":"power","friendly_name":"Power","supported_features":0,"unit_of_measurement":"W"}`
	if got := dumps(t, s.Attributes); got != want {
		t.Fatalf("restored attributes\n got %s\nwant %s", got, want)
	}
	// The integration comes up: the restored state is replaced.
	p := m.NewPlatform("sensor", "demo", PlatformOptions{})
	ent := &goldenEntity{}
	ent.Attr.UniqueID = new("u1")
	ent.Attr.Name = Str("Power")
	ent.Attr.State = int64(12)
	ent.Attr.ShouldPoll = Set(false)
	_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
	if got := state(t, h, "sensor.power"); got != "12" {
		t.Fatalf("state after add %s", got)
	}
	// Removing the entity leaves the restored state again.
	p.RemoveEntity(context.Background(), "sensor.power")
	if got := state(t, h, "sensor.power"); got != StateUnavailable {
		t.Fatalf("state after remove %s", got)
	}
	// Renaming it in the registry moves the restored state.
	if _, err := reg.Entities.UpdateEntity("sensor.power", registry.EntityUpdate{NewEntityID: registry.Set("sensor.watts")}); err != nil {
		t.Fatal(err)
	}
	if h.States.Get("sensor.power") != nil || state(t, h, "sensor.watts") != StateUnavailable {
		t.Fatalf("restored state not moved: %v", h.States.EntityIDs())
	}
	// Removing the registry entry removes the restored state.
	reg.Entities.Remove("sensor.watts")
	if h.States.Get("sensor.watts") != nil {
		t.Fatal("restored state survives registry removal")
	}
}

func TestContextIsRecent(t *testing.T) {
	e := newEnv(t, nil)
	p := e.m.NewPlatform("sensor", "demo", PlatformOptions{})
	ent := &goldenEntity{}
	ent.Attr.Name = Str("Ctx")
	ent.Attr.ShouldPoll = Set(false)
	_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
	c := core.NewContext("", "")
	ent.SetContext(c)
	Apply(ent, func() { ent.Attr.State = "1" })
	if got := e.hass.States.Get("sensor.ctx").Context; got != c {
		t.Fatalf("context not used: %v", got)
	}
	e.clock.Advance(ContextRecentTime + time.Second)
	Apply(ent, func() { ent.Attr.State = "2" })
	if got := e.hass.States.Get("sensor.ctx").Context; got == c {
		t.Fatal("stale context reused")
	}
}

func TestCustomize(t *testing.T) {
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk})
	reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: noTimers}})
	_ = reg.Load()
	h.Start()
	m := NewManager(h, reg, Options{
		Translator: func(string, string, string) map[string]string { return nil },
		Customize: func(id string) *pyval.Dict {
			if id == "light.lamp" {
				return pyval.DictOf("friendly_name", "Custom", "icon", "mdi:lamp")
			}
			return nil
		},
	})
	p := m.NewPlatform("light", "demo", PlatformOptions{})
	ent := &goldenEntity{}
	ent.Attr.Name = Str("Lamp")
	ent.Attr.ShouldPoll = Set(false)
	_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
	if got := dumps(t, h.States.Get("light.lamp").Attributes); got != `{"friendly_name":"Custom","icon":"mdi:lamp"}` {
		t.Fatal(got)
	}
}

func TestAddTwiceAndSources(t *testing.T) {
	e := newEnv(t, nil)
	p := e.m.NewPlatform("switch", "demo", PlatformOptions{})
	ent := &goldenToggle{}
	ent.Attr.Name = Str("Plug")
	ent.Attr.ShouldPoll = Set(false)
	_ = p.AddEntities(context.Background(), []Entity{ent}, false, nil)
	if src, ok := e.m.Source("switch.plug"); !ok || src.Domain != "demo" {
		t.Fatalf("source %v %v", src, ok)
	}
	if err := p.addEntity(context.Background(), ent, false, nil); err == nil ||
		err.Error() != "Entity 'switch.plug' cannot be added a second time to an entity platform" {
		t.Fatalf("second add: %v", err)
	}
	if got := String(ent); got != "<entity switch.plug=unknown>" {
		t.Fatal(got)
	}
	Remove(context.Background(), ent, false)
	if _, ok := e.m.Source("switch.plug"); ok {
		t.Fatal("source kept after removal")
	}
}
