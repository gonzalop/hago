package humidifier

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// goldenHumidifier implements TurnOn, TurnOff, SetHumidity and SetMode;
// a method the spec does not define raises NotImplementedError.
type goldenHumidifier struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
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

func (g *goldenHumidifier) SetAttr(name string, v any) bool {
	switch name {
	case "is_on":
		g.AttrIsOn = platformtest.OptBool(v)
	case "action":
		g.AttrAction = platformtest.OptStr(v)
	case "current_humidity":
		g.AttrCurrentHumidity = v
	case "target_humidity":
		g.AttrTargetHumidity = v
	case "mode":
		g.AttrMode = platformtest.OptStr(v)
	case "available_modes":
		g.AttrAvailableModes = strs(v)
	case "min_humidity":
		g.AttrMinHumidity = v
	case "max_humidity":
		g.AttrMaxHumidity = v
	case "target_humidity_step":
		g.AttrTargetHumidityStep = v
	default:
		return false
	}
	return true
}

func (g *goldenHumidifier) call(method string, p *pyval.Dict) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, p)
}

func (g *goldenHumidifier) TurnOn(_ context.Context, p *pyval.Dict) error {
	return g.call("async_turn_on", p)
}

func (g *goldenHumidifier) TurnOff(_ context.Context, p *pyval.Dict) error {
	return g.call("async_turn_off", p)
}

func (g *goldenHumidifier) SetHumidity(_ context.Context, humidity int64) error {
	return g.call("async_set_humidity", pyval.DictOf(AttrHumidity, humidity))
}

func (g *goldenHumidifier) SetMode(_ context.Context, mode string) error {
	return g.call("async_set_mode", pyval.DictOf(AttrMode, mode))
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenHumidifier{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
