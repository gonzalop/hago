package fan

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// goldenFan implements every fan method; a method the spec does not
// define behaves as FanEntity's.
type goldenFan struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenFan) has(method string) bool {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	return m || r
}

func optInt(v any) *int64 {
	if v == nil {
		return nil
	}
	n := platformtest.Int(v)
	return &n
}

func strs(v any) []string {
	if v == nil {
		return nil
	}
	items, _ := pyval.ToSlice(v)
	out := []string{}
	for _, it := range items {
		out = append(out, pyval.Str(it))
	}
	return out
}

func (g *goldenFan) SetAttr(name string, v any) bool {
	switch name {
	case "percentage":
		g.AttrPercentage = optInt(v)
	case "speed_count":
		g.AttrSpeedCount = platformtest.Int(v)
	case "preset_modes":
		g.AttrPresetModes = strs(v)
	case "preset_mode":
		g.AttrPresetMode = platformtest.OptStr(v)
	case "oscillating":
		g.AttrOscillating = platformtest.OptBool(v)
	case "current_direction":
		g.AttrCurrentDirection = platformtest.OptStr(v)
	default:
		return false
	}
	return true
}

func (g *goldenFan) call(method string, kv ...any) error {
	if !g.has(method) {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, pyval.DictOf(kv...))
}

func (g *goldenFan) TurnOn(_ context.Context, p *pyval.Dict) error {
	if !g.has("async_turn_on") {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke("async_turn_on", p)
}

func (g *goldenFan) TurnOff(_ context.Context, p *pyval.Dict) error {
	if !g.has("async_turn_off") {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke("async_turn_off", p)
}

func (g *goldenFan) SetPercentage(ctx context.Context, pct int64) error {
	if !g.has("async_set_percentage") {
		// FanEntity.async_set_percentage.
		if pct == 0 {
			if err := g.TurnOff(ctx, pyval.NewDict()); err != nil {
				return err
			}
		}
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke("async_set_percentage", pyval.DictOf("percentage", pct))
}

func (g *goldenFan) SetPresetMode(_ context.Context, mode string) error {
	return g.call("async_set_preset_mode", "preset_mode", mode)
}

func (g *goldenFan) SetDirection(_ context.Context, d string) error {
	return g.call("async_set_direction", "direction", d)
}

func (g *goldenFan) Oscillate(_ context.Context, on bool) error {
	return g.call("async_oscillate", "oscillating", on)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenFan{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
