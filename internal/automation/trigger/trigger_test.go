package trigger

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
)

// TestShutdownTrigger checks homeassistant event: shutdown runs as a
// shutdown job, before homeassistant_stop, and not once removed.
func TestShutdownTrigger(t *testing.T) {
	for _, removed := range []bool{false, true} {
		h := core.New(core.Options{})
		v := cv.New(template.NewProductionEnv(h, newTestConfig(), nil))
		e := &Env{Hass: h, Cond: &condition.Env{Hass: h}, CV: func() *cv.V { return v }}
		static, err := v.Trigger(pyval.DictOf("trigger", "homeassistant", "event", "shutdown"))
		if err != nil {
			t.Fatal(err)
		}
		validated, err := e.ValidateList(static.(*pyval.List))
		if err != nil {
			t.Fatal(err)
		}
		var order []string
		h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { order = append(order, "stop") })
		remove, err := e.Initialize(validated, func(vars *pyval.Dict, _ *core.Context) {
			trig, _ := vars.GetStr("trigger")
			d, _ := trig.(*pyval.Dict).GetStr("description")
			order = append(order, d.(string))
		}, "test", "Test", func(slog.Level, string) {}, nil)
		if err != nil || remove == nil {
			t.Fatalf("initialize: attached %v, %v", remove != nil, err)
		}
		if removed {
			remove()
		}
		h.Stop(context.Background())
		h.BlockTillDone()
		want := "[Home Assistant stopping stop]"
		if removed {
			want = "[stop]"
		}
		if got := fmtList(order); got != want {
			t.Errorf("removed=%v: order %v, want %s", removed, order, want)
		}
	}
}

func fmtList(l []string) string {
	out := "["
	for i, s := range l {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out + "]"
}

func TestHomeAssistantSystemStateAndUpdated(t *testing.T) {
	h := core.New(core.Options{})
	h.PreviousVersion = "2026.11.0"
	v := cv.New(template.NewProductionEnv(h, newTestConfig(), nil))
	cond := &condition.Env{Hass: h, Config: func() condition.Config { return newTestConfig() }}
	e := &Env{Hass: h, Cond: cond, CV: func() *cv.V { return v }}

	staticTrig, err := v.Trigger(pyval.NewList(
		pyval.DictOf("trigger", "homeassistant.restart_required"),
		pyval.DictOf("trigger", "homeassistant.host_reboot_required"),
		pyval.DictOf("trigger", "homeassistant.updated"),
	))
	if err != nil {
		t.Fatal(err)
	}
	validatedTrig, err := e.ValidateList(staticTrig.(*pyval.List))
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var got []string
	remove, err := e.Initialize(validatedTrig, func(vars *pyval.Dict, _ *core.Context) {
		trig := vars.Value("trigger").(*pyval.Dict)
		p, _ := trig.GetStr("platform")
		d, _ := trig.GetStr("description")
		extra := ""
		if src, ok := trig.GetStr("sources"); ok {
			extra = ":" + pyval.Repr(src)
		}
		if fv, ok := trig.GetStr("from_version"); ok {
			tv, _ := trig.GetStr("to_version")
			extra = ":" + fv.(string) + "->" + tv.(string)
		}
		mu.Lock()
		got = append(got, p.(string)+":"+d.(string)+extra)
		mu.Unlock()
	}, "test", "Test", func(slog.Level, string) {}, nil)
	if err != nil || remove == nil {
		t.Fatalf("initialize: attached=%v err=%v", remove != nil, err)
	}
	defer remove()

	staticCond := pyval.NewList()
	for _, x := range []*pyval.Dict{
		pyval.DictOf("condition", "homeassistant.restart_required"),
		pyval.DictOf("condition", "homeassistant.host_reboot_required"),
	} {
		s, err := v.Condition(x)
		if err != nil {
			t.Fatal(err)
		}
		staticCond.Items = append(staticCond.Items, s)
	}
	validatedCond, err := cond.ValidateList(staticCond)
	if err != nil {
		t.Fatal(err)
	}
	var checkers []condition.Checker
	for _, x := range validatedCond.Items {
		ch, err := cond.FromConfig(x.(*pyval.Dict))
		if err != nil {
			t.Fatal(err)
		}
		checkers = append(checkers, ch)
	}

	check := func(idx int, want bool) {
		t.Helper()
		r, err := checkers[idx].Check(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if (r == condition.True) != want {
			t.Fatalf("cond[%d] = %v, want %v", idx, r == condition.True, want)
		}
	}

	check(0, false)
	check(1, false)

	h.SetRestartRequired("alpha")
	h.SetRestartRequired("beta") // already required -> does not re-fire
	h.DismissSystemState()
	check(0, true)

	h.SetHostRebootRequired(true)
	h.SetHostRebootRequired(true) // no-op
	h.SetHostRebootRequired(false)
	h.SetHostRebootRequired(true) // fires again on false -> true
	check(1, true)

	if err := h.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	h.BlockTillDone()

	want := "[homeassistant.restart_required:Home Assistant restart required:['alpha'] " +
		"homeassistant.host_reboot_required:host reboot required " +
		"homeassistant.host_reboot_required:host reboot required " +
		"homeassistant.updated:Home Assistant updated:2026.11.0->" + compat.HAVersion + "]"
	mu.Lock()
	defer mu.Unlock()
	if fmtList(got) != want {
		t.Errorf("got  %s\nwant %s", fmtList(got), want)
	}
}

func TestButtonHeldTimeout(t *testing.T) {
	start := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clock := core.NewManualClock(start)
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Timers: clock})
	reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion,
		Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } }}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{Translator: func(string, string, string) map[string]string { return nil }})
	if err := h.States.Set("event.btn", "unknown", pyval.DictOf(
		"device_class", "button",
		"event_types", pyval.NewList("long_press_start", "long_press_end"),
	), core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	v := cv.New(template.NewProductionEnv(h, newTestConfig(), nil))
	cond := &condition.Env{Hass: h, Config: func() condition.Config { return newTestConfig() }, Manager: func() *entity.Manager { return m }}
	e := &Env{Hass: h, Cond: cond, CV: func() *cv.V { return v }}

	static, err := v.Trigger(pyval.DictOf("trigger", "button.held",
		"options", pyval.DictOf("interval", int64(10)),
		"target", pyval.DictOf("entity_id", "event.btn")))
	if err != nil {
		t.Fatal(err)
	}
	validated, err := e.ValidateList(static.(*pyval.List))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var counts []int64
	remove, err := e.Initialize(validated, func(vars *pyval.Dict, _ *core.Context) {
		trig := vars.Value("trigger").(*pyval.Dict)
		rc, _ := trig.GetStr("repeat_count")
		mu.Lock()
		counts = append(counts, rc.(int64))
		mu.Unlock()
	}, "test", "Test", func(slog.Level, string) {}, nil)
	if err != nil || remove == nil {
		t.Fatalf("initialize: attached=%v err=%v", remove != nil, err)
	}
	defer remove()

	if err := h.States.Set("event.btn", "2026-06-15T12:00:01+00:00", pyval.DictOf(
		"device_class", "button",
		"event_type", "long_press_start",
		"event_types", pyval.NewList("long_press_start", "long_press_end"),
	), core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	h.BlockTillDone()
	// Advance 40s in 10s steps: fires at 0s (0), 10s (1), 20s (2), and stops before 30s.
	for range 4 {
		clock.Jump(10 * time.Second)
		h.BlockTillDone()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(counts) != 3 || counts[0] != 0 || counts[1] != 1 || counts[2] != 2 {
		t.Errorf("repeat counts = %v, want [0 1 2]", counts)
	}
}
