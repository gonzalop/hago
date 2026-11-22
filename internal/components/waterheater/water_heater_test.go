package waterheater

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
)

type goldenWaterHeater struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenWaterHeater) has(method string) bool {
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

func (g *goldenWaterHeater) SetAttr(name string, v any) bool {
	switch name {
	case "native_temperature_unit":
		g.AttrNativeTemperatureUnit = pyval.Str(v)
	case "precision":
		g.AttrPrecision = optF(v)
	case "current_operation":
		g.AttrCurrentOperation = platformtest.OptStr(v)
	case "operation_list":
		g.AttrOperationList = strs(v)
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
	case "is_away_mode_on":
		g.AttrIsAwayModeOn = platformtest.OptBool(v)
	case "min_temp":
		g.AttrMinTemp = optF(v)
	case "max_temp":
		g.AttrMaxTemp = optF(v)
	default:
		return false
	}
	return true
}

func (g *goldenWaterHeater) call(method string, args any) error {
	if !g.has(method) {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, args)
}

func (g *goldenWaterHeater) SetTemperature(_ context.Context, kw *pyval.Dict) error {
	return g.call("async_set_temperature", kw)
}

func (g *goldenWaterHeater) SetOperationMode(_ context.Context, m string) error {
	return g.call("async_set_operation_mode", pyval.NewList(m))
}

func (g *goldenWaterHeater) TurnOn(context.Context) error {
	return g.call("async_turn_on", nil)
}

func (g *goldenWaterHeater) TurnOff(context.Context) error {
	return g.call("async_turn_off", nil)
}

func (g *goldenWaterHeater) TurnAwayModeOn(context.Context) error {
	return g.call("async_turn_away_mode_on", nil)
}

func (g *goldenWaterHeater) TurnAwayModeOff(context.Context) error {
	return g.call("async_turn_away_mode_off", nil)
}

func TestGolden(t *testing.T) {
	platformtest.ReplayExt(t, Domain, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenWaterHeater{spec: spec, rec: rec}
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
