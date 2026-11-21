package climate

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
)

// goldenClimate implements every climate method; a method the spec does
// not define behaves as ClimateEntity's.
type goldenClimate struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenClimate) has(method string) bool {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	return m || r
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

func optF(v any) entity.Opt[float64] {
	if f := platformtest.OptFloat(v); f != nil {
		return entity.Set(*f)
	}
	return entity.Opt[float64]{}
}

func (g *goldenClimate) SetAttr(name string, v any) bool {
	switch name {
	case "native_temperature_unit":
		g.AttrNativeTemperatureUnit = pyval.Str(v)
	case "precision":
		g.AttrPrecision = optF(v)
	case "current_humidity":
		g.AttrCurrentHumidity = v
	case "target_humidity":
		g.AttrTargetHumidity = v
	case "hvac_mode":
		g.AttrHVACMode = platformtest.OptStr(v)
	case "hvac_modes":
		g.AttrHVACModes = strs(v)
	case "hvac_action":
		g.AttrHVACAction = platformtest.OptStr(v)
	case "native_current_temperature":
		g.AttrNativeCurrentTemperature = platformtest.OptFloat(v)
	case "native_target_temperature":
		g.AttrNativeTargetTemperature = platformtest.OptFloat(v)
	case "native_target_temperature_high":
		g.AttrNativeTargetTemperatureHigh = platformtest.OptFloat(v)
	case "native_target_temperature_low":
		g.AttrNativeTargetTemperatureLow = platformtest.OptFloat(v)
	case "target_temperature_step":
		g.AttrTargetTemperatureStep = platformtest.OptFloat(v)
	case "target_humidity_step":
		if v == nil {
			g.AttrTargetHumidityStep = nil
		} else {
			n := platformtest.Int(v)
			g.AttrTargetHumidityStep = &n
		}
	case "preset_mode":
		g.AttrPresetMode = platformtest.OptStr(v)
	case "preset_modes":
		g.AttrPresetModes = strs(v)
	case "fan_mode":
		g.AttrFanMode = platformtest.OptStr(v)
	case "fan_modes":
		g.AttrFanModes = strs(v)
	case "swing_mode":
		g.AttrSwingMode = platformtest.OptStr(v)
	case "swing_modes":
		g.AttrSwingModes = strs(v)
	case "swing_horizontal_mode":
		g.AttrSwingHorizontalMode = platformtest.OptStr(v)
	case "swing_horizontal_modes":
		g.AttrSwingHorizontalModes = strs(v)
	case "min_temp":
		g.AttrMinTemp = optF(v)
	case "max_temp":
		g.AttrMaxTemp = optF(v)
	case "min_humidity":
		g.AttrMinHumidity = optF(v)
	case "max_humidity":
		g.AttrMaxHumidity = optF(v)
	default:
		return false
	}
	return true
}

func (g *goldenClimate) call(method string, args any) error {
	if !g.has(method) {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, args)
}

func (g *goldenClimate) SetTemperature(_ context.Context, kw *pyval.Dict) error {
	return g.call("async_set_temperature", kw)
}

func (g *goldenClimate) SetHumidity(_ context.Context, h int64) error {
	return g.call("async_set_humidity", pyval.NewList(h))
}

func (g *goldenClimate) SetFanMode(_ context.Context, m string) error {
	return g.call("async_set_fan_mode", pyval.NewList(m))
}

func (g *goldenClimate) SetHVACMode(_ context.Context, m string) error {
	return g.call("async_set_hvac_mode", pyval.NewList(m))
}

func (g *goldenClimate) SetSwingMode(_ context.Context, m string) error {
	return g.call("async_set_swing_mode", pyval.NewList(m))
}

func (g *goldenClimate) SetSwingHorizontalMode(_ context.Context, m string) error {
	return g.call("async_set_swing_horizontal_mode", pyval.NewList(m))
}

func (g *goldenClimate) SetPresetMode(_ context.Context, m string) error {
	return g.call("async_set_preset_mode", pyval.NewList(m))
}

func (g *goldenClimate) TurnOn(ctx context.Context) error {
	if g.has("async_turn_on") {
		return g.rec.Invoke("async_turn_on", nil)
	}
	return DefaultTurnOn(ctx, g)
}

func (g *goldenClimate) TurnOff(ctx context.Context) error {
	if g.has("async_turn_off") {
		return g.rec.Invoke("async_turn_off", nil)
	}
	return DefaultTurnOff(ctx, g)
}

func TestGolden(t *testing.T) {
	platformtest.ReplayExt(t, Domain, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenClimate{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	}, platformtest.ExtOptions{UnitSystem: func(env *platformtest.Env, key string, _ bool) {
		s, err := units.SystemFor(key)
		if err != nil {
			t.Fatal(err)
		}
		units.SetFor(env.Hass, s)
	}})
}
