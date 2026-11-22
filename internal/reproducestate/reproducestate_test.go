package reproducestate

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

type logCap struct {
	mu    sync.Mutex
	lines []string
}

func (c *logCap) Enabled(context.Context, slog.Level) bool { return true }
func (c *logCap) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	c.lines = append(c.lines, r.Message)
	c.mu.Unlock()
	return nil
}
func (c *logCap) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCap) WithGroup(string) slog.Handler      { return c }

func mkState(t *testing.T, id, st string, attrs *pyval.Dict) *core.State {
	t.Helper()
	s, err := core.NewState(id, st, attrs, time.Time{}, time.Time{}, time.Time{}, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEdgeCases(t *testing.T) {
	ctx := context.Background()
	logs := &logCap{}
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(logs)})

	var calls []string
	rec := func(domain string, services ...string) {
		for _, svc := range services {
			d, s := domain, svc
			h.Services.Register(d, s, &core.Service{
				Handler: func(_ context.Context, c *core.ServiceCall) (*pyval.Dict, error) {
					if d == "input_number" && s == "set_value" {
						if v, _ := c.Data.GetStr("value"); v == "999" {
							return nil, schema.Errorf("out of range")
						}
					}
					r, err := pyval.JSONDumps(c.Data, pyval.JSONOptions{Indent: -1})
					if err != nil {
						return nil, err
					}
					calls = append(calls, d+"."+s+":"+r)
					return nil, nil
				},
			})
		}
	}

	rec("cover", "open_cover", "close_cover", "set_cover_position", "open_cover_tilt", "close_cover_tilt", "set_cover_tilt_position")
	rec("fan", "turn_on", "turn_off", "set_preset_mode")
	rec("humidifier", "turn_off")
	rec("input_number", "set_value")
	rec("light", "turn_on")
	rec("lock", "open", "lock")
	rec("timer", "pause", "cancel")
	rec("vacuum", "stop", "pause", "return_to_base")
	rec("water_heater", "turn_on", "turn_off")

	// Set current states.
	_ = h.States.Set("cover.open_only", "closed", pyval.DictOf("supported_features", int64(3|16|32)), core.SetOptions{})
	_ = h.States.Set("cover.pos_only", "open", pyval.DictOf("supported_features", int64(4|128), "current_position", int64(50), "current_tilt_position", int64(50)), core.SetOptions{})
	_ = h.States.Set("fan.p", "on", pyval.DictOf("preset_mode", "auto"), core.SetOptions{})
	_ = h.States.Set("group.loop1", "off", pyval.DictOf("entity_id", pyval.NewList("group.loop2", "lock.door")), core.SetOptions{})
	_ = h.States.Set("group.loop2", "off", pyval.DictOf("entity_id", pyval.NewList("group.loop1")), core.SetOptions{})
	_ = h.States.Set("humidifier.h", "on", nil, core.SetOptions{})
	_ = h.States.Set("input_number.n", "1", nil, core.SetOptions{})
	_ = h.States.Set("light.fallback", "off", nil, core.SetOptions{})
	_ = h.States.Set("lock.door", "locked", nil, core.SetOptions{})
	_ = h.States.Set("timer.p", "active", pyval.DictOf("duration", "0:01:00"), core.SetOptions{})
	_ = h.States.Set("timer.c", "active", pyval.DictOf("duration", "0:01:00"), core.SetOptions{})
	_ = h.States.Set("vacuum.v1", "cleaning", nil, core.SetOptions{})
	_ = h.States.Set("vacuum.v2", "cleaning", nil, core.SetOptions{})
	_ = h.States.Set("vacuum.v3", "cleaning", nil, core.SetOptions{})
	_ = h.States.Set("water_heater.w", "eco", nil, core.SetOptions{})

	targets := []*core.State{
		mkState(t, "cover.open_only", "open", pyval.DictOf("current_position", int64(100), "current_tilt_position", int64(0))),
		mkState(t, "cover.pos_only", "closed", nil),
		mkState(t, "fan.p", "on", pyval.DictOf("preset_mode", "sleep")),
		mkState(t, "group.loop1", "open", nil),
		mkState(t, "humidifier.h", "off", nil),
		mkState(t, "input_number.n", "999", nil),
		mkState(t, "light.fallback", "on", pyval.DictOf("xy_color", pyval.NewList(0.5, 0.5))),
		mkState(t, "timer.p", "paused", pyval.DictOf("duration", "0:01:00")),
		mkState(t, "timer.c", "idle", pyval.DictOf("duration", "0:01:00")),
		mkState(t, "vacuum.v1", "idle", nil),
		mkState(t, "vacuum.v2", "paused", nil),
		mkState(t, "vacuum.v3", "returning", nil),
		mkState(t, "water_heater.w", "on", nil),
	}
	if err := Reproduce(ctx, h, core.NewContext("", ""), targets, pyval.DictOf("transition", 3.0)); err != nil {
		t.Fatal(err)
	}

	wantCalls := []string{
		`cover.open_cover:{"entity_id": "cover.open_only"}`,
		`cover.close_cover_tilt:{"entity_id": "cover.open_only"}`,
		`cover.set_cover_position:{"entity_id": "cover.pos_only", "position": 0}`,
		`cover.set_cover_tilt_position:{"entity_id": "cover.pos_only", "tilt_position": 0}`,
		`fan.set_preset_mode:{"entity_id": "fan.p", "preset_mode": "sleep"}`,
		`lock.open:{"entity_id": "lock.door"}`,
		`humidifier.turn_off:{"entity_id": "humidifier.h"}`,
		`light.turn_on:{"entity_id": "light.fallback", "transition": 3.0, "xy_color": [0.5, 0.5]}`,
		`timer.pause:{"entity_id": "timer.p"}`,
		`timer.cancel:{"entity_id": "timer.c"}`,
		`vacuum.stop:{"entity_id": "vacuum.v1"}`,
		`vacuum.pause:{"entity_id": "vacuum.v2"}`,
		`vacuum.return_to_base:{"entity_id": "vacuum.v3"}`,
		`water_heater.turn_on:{"entity_id": "water_heater.w"}`,
	}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("calls:\n got %v\nwant %v", calls, wantCalls)
	}
	if len(logs.lines) != 1 || !strings.Contains(logs.lines[0], "Unable to reproduce state for input_number.n: out of range") {
		t.Fatalf("logs: %v", logs.lines)
	}
}
