package template

import (
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

type trackRecorder struct {
	mu  sync.Mutex
	got []any
}

func (r *trackRecorder) action(_ *core.Event, res TrackResult) {
	r.mu.Lock()
	r.got = append(r.got, res.Result)
	r.mu.Unlock()
}

func (r *trackRecorder) expect(t *testing.T, want ...any) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got) != len(want) {
		t.Fatalf("results %v, want %v", r.got, want)
	}
	for i := range want {
		if !pyval.Equal(r.got[i], want[i]) {
			t.Fatalf("results %v, want %v", r.got, want)
		}
	}
}

func newTrackHass(t *testing.T) (*core.Hass, *core.ManualClock, *Env) {
	t.Helper()
	clk := core.NewManualClock(time.Date(2026, 1, 1, 12, 0, 30, 0, time.UTC))
	h := core.New(core.Options{Clock: clk, Timers: clk, Log: slog.New(slog.DiscardHandler)})
	e := NewHassEnv(&Hass{States: h.States})
	e.Now = h.Now
	return h, clk, e
}

// Iterating a domain rate limits re-renders to one a second, except for
// entities the template names.
func TestTrackRateLimit(t *testing.T) {
	h, clk, e := newTrackHass(t)
	var r trackRecorder
	tr := e.Track(h, "{{ states('sensor.named') }}:{% for s in states.sensor %}{{ s.state }}{% endfor %}", nil, RenderOptions{}, r.action)
	defer tr.Remove()
	tr.Refresh()
	r.expect(t, "unknown:")

	set := func(id, state string) { _ = h.States.Set(id, state, nil, core.SetOptions{}) }
	set("sensor.a", "1")
	set("sensor.a", "2")
	r.expect(t, "unknown:")
	clk.Advance(time.Second)
	r.expect(t, "unknown:", "unknown:2")

	set("sensor.named", "x")
	r.expect(t, "unknown:", "unknown:2", "x:2x")
	set("light.other", "on")
	clk.Advance(time.Minute)
	r.expect(t, "unknown:", "unknown:2", "x:2x")
}

// Templates reading the clock re-render at the start of every minute.
func TestTrackTime(t *testing.T) {
	h, clk, e := newTrackHass(t)
	var r trackRecorder
	tr := e.Track(h, "{{ now().minute }}", nil, RenderOptions{}, r.action)
	tr.Refresh()
	clk.Advance(time.Minute)
	r.expect(t, int64(0), int64(1))
	tr.Remove()
	clk.Advance(time.Minute)
	r.expect(t, int64(0), int64(1))
}

func TestTrackSuperTemplateAndLifecycle(t *testing.T) {
	h, clk, e := newTrackHass(t)
	_ = h.States.Set("binary_sensor.avail", "off", nil, core.SetOptions{})
	_ = h.States.Set("sensor.val", "10", nil, core.SetOptions{})

	var mu sync.Mutex
	var events [][]TrackResult
	tr := e.TrackTemplates(h, []TrackTemplate{
		{Src: "{{ is_state('binary_sensor.avail', 'on') }}"},
		{Src: "{{ states('sensor.val') }}"},
	}, true, RenderOptions{}, func(_ *core.Event, rs []TrackResult) {
		mu.Lock()
		events = append(events, rs)
		mu.Unlock()
	})
	defer tr.Remove()

	tr.Refresh()
	// Super template is false, so only index 0 should deliver.
	mu.Lock()
	if len(events) != 1 || len(events[0]) != 1 || events[0][0].Index != 0 || events[0][0].Result != false {
		t.Fatalf("initial super=false events = %+v, want [{Index:0 Result:false}]", events)
	}
	mu.Unlock()

	// Updating sensor.val while super is false must not trigger index 1.
	_ = h.States.Set("sensor.val", "20", nil, core.SetOptions{})
	mu.Lock()
	if len(events) != 1 {
		t.Fatalf("unexpected delivery while super=false: %+v", events)
	}
	mu.Unlock()

	// Flipping super to true must re-render both templates.
	_ = h.States.Set("binary_sensor.avail", "on", nil, core.SetOptions{})
	mu.Lock()
	if len(events) != 2 || len(events[1]) != 2 || events[1][0].Result != true || events[1][1].Result != int64(20) {
		t.Fatalf("super false->true events = %+v, want [true, 20]", events)
	}
	mu.Unlock()

	// FilterLifecycle: template using states.light | list only triggers on add/remove, not value change.
	var r trackRecorder
	trLife := e.Track(h, "{{ states.light | map(attribute='entity_id') | list | count }}", nil, RenderOptions{}, r.action)
	defer trLife.Remove()
	trLife.Refresh()
	r.expect(t, int64(0))

	_ = h.States.Set("light.a", "on", nil, core.SetOptions{})
	clk.Advance(time.Second)
	r.expect(t, int64(0), int64(1))
	_ = h.States.Set("light.a", "off", nil, core.SetOptions{})
	clk.Advance(time.Second)
	r.expect(t, int64(0), int64(1))
	h.States.Remove("light.a", nil)
	clk.Advance(time.Second)
	r.expect(t, int64(0), int64(1), int64(0))
}
