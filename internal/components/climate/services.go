package climate

import (
	"context"
	"slices"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// convertible are CONVERTIBLE_ATTRIBUTE.
var convertible = []string{AttrTemperature, AttrTargetTempLow, AttrTargetTempHigh}

func invalid(key string, ph ...string) error {
	e := &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: key}
	if len(ph) > 0 {
		e.Placeholders = map[string]string{}
		for i := 0; i+1 < len(ph); i += 2 {
			e.Placeholders[ph[i]] = ph[i+1]
			e.Order = append(e.Order, ph[i])
		}
	}
	return e
}

// truthyFloat is the walrus test on an optional float argument.
func truthyFloat(d *pyval.Dict, key string) (float64, bool) {
	v, _ := d.GetStr(key)
	f, ok := v.(float64)
	return f, ok && f != 0
}

// setTemperature is _async_service_temperature_set.
func setTemperature(ctx context.Context, c Climate, data *pyval.Dict) error {
	type props struct {
		sf          int64
		minT, maxT  number
		native, sys string
		prec        float64
	}
	e := c.ClimateEntity()
	p := read(c, func() props {
		var p props
		p.sf = features(c)
		p.minT, p.maxT, _, _ = e.limits(c)
		p.native, p.sys, p.prec = c.NativeTemperatureUnit(), e.systemUnit(), c.Precision()
		return p
	})
	if _, ok := data.GetStr(AttrTemperature); ok && p.sf&FeatureTargetTemperature == 0 {
		return invalid("missing_target_temperature_entity_feature")
	}
	if _, ok := data.GetStr(AttrTargetTempLow); ok && p.sf&FeatureTargetTemperatureRange == 0 {
		return invalid("missing_target_temperature_range_entity_feature")
	}
	if low, ok := truthyFloat(data, AttrTargetTempLow); ok {
		if high, ok := truthyFloat(data, AttrTargetTempHigh); ok && low > high {
			return invalid("low_temp_higher_than_high_temp")
		}
	}
	shownMin := displayTemp(p.sys, p.minT, p.native, p.prec)
	shownMax := displayTemp(p.sys, p.maxT, p.native, p.prec)
	kwargs := pyval.NewDict()
	for i := range data.Len() {
		k, v := data.At(i)
		if !slices.Contains(convertible, k.(string)) {
			_ = kwargs.Set(k, v)
			continue
		}
		temp := v.(float64)
		check, err := units.Temperature.Convert(temp, &p.sys, &p.native)
		if err != nil {
			return err
		}
		if (check < p.minT.v && temp < toFloat(shownMin)) || (check > p.maxT.v && temp > toFloat(shownMax)) {
			return invalid("temp_out_of_range", "check_temp", pyval.Str(temp),
				"min_temp", pyval.Str(shownMin), "max_temp", pyval.Str(shownMax))
		}
		// min(max(check_temp, min_temp), max_temp) keeps the operand.
		out := number{check, false}
		if out.v < p.minT.v {
			out = p.minT
		}
		if out.v > p.maxT.v {
			out = p.maxT
		}
		_ = kwargs.Set(k, out.value())
	}
	if s, ok := c.(TemperatureSetter); ok {
		return s.SetTemperature(ctx, kwargs)
	}
	return entity.ErrNotImplemented
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	}
	return 0
}

// setHumidity is _async_service_humidity_set.
func setHumidity(ctx context.Context, c Climate, humidity int64) error {
	e := c.ClimateEntity()
	lim := read(c, func() [2]number { _, _, lo, hi := e.limits(c); return [2]number{lo, hi} })
	minH, maxH := lim[0], lim[1]
	if float64(humidity) < minH.v || float64(humidity) > maxH.v {
		return invalid("humidity_out_of_range", "humidity", pyval.Str(humidity),
			"min_humidity", pyval.Str(minH.value()), "max_humidity", pyval.Str(maxH.value()))
	}
	if s, ok := c.(HumiditySetter); ok {
		return s.SetHumidity(ctx, humidity)
	}
	return entity.ErrNotImplemented
}

// modeService is an async_handle_set_*_mode_service: the mode is checked
// against the entity's modes, then set.
func modeService(kind string, modes func(Climate) []string, set func(context.Context, Climate, string) error) func(context.Context, Climate, *pyval.Dict, string) error {
	return func(ctx context.Context, c Climate, _ *pyval.Dict, mode string) error {
		if err := validMode(kind, mode, read(c, func() []string { return modes(c) })); err != nil {
			return err
		}
		return set(ctx, c, mode)
	}
}

// Setup creates the climate component and registers the services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	f, opt, req := schema.F, schema.Optional, schema.Required
	hvacMode := schema.CoerceStrEnum("HVACMode", nil, HVACModes...)
	asClimate := func(fn func(ctx context.Context, c Climate, data *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			ce, ok := e.(Climate)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			data := call.Data
			if data == nil {
				data = pyval.NewDict()
			}
			return nil, fn(ctx, ce, data)
		}
	}
	reg := func(name string, s entity.Service, fn func(ctx context.Context, c Climate, data *pyval.Dict) error) {
		s.Func = asClimate(fn)
		c.RegisterEntityService(name, s)
	}
	feat := func(fs ...int64) entity.Service { return entity.Service{RequiredFeatures: fs} }
	reg(entity.ServiceTurnOn, feat(FeatureTurnOn), func(ctx context.Context, c Climate, _ *pyval.Dict) error {
		return TurnOn(ctx, c)
	})
	reg(entity.ServiceTurnOff, feat(FeatureTurnOff), func(ctx context.Context, c Climate, _ *pyval.Dict) error {
		return TurnOff(ctx, c)
	})
	reg(entity.ServiceToggle, feat(FeatureTurnOff, FeatureTurnOn), func(ctx context.Context, c Climate, _ *pyval.Dict) error {
		return Toggle(ctx, c)
	})
	reg(ServiceSetHVACMode, entity.Service{Fields: []schema.Field{f(req(AttrHVACMode), hvacMode)}},
		func(ctx context.Context, c Climate, d *pyval.Dict) error {
			return modeService("hvac", Climate.HVACModes, SetHVACMode)(ctx, c, d, modeArg(d, AttrHVACMode))
		})
	mode := func(name, arg, kind string, feature int64, modes func(Climate) []string,
		set func(context.Context, Climate, string) error) {
		s := feat(feature)
		s.Fields = []schema.Field{f(req(arg), schema.String)}
		reg(name, s, func(ctx context.Context, c Climate, d *pyval.Dict) error {
			return modeService(kind, modes, set)(ctx, c, d, modeArg(d, arg))
		})
	}
	mode(ServiceSetPresetMode, AttrPresetMode, "preset", FeaturePresetMode, Climate.PresetModes,
		func(ctx context.Context, c Climate, m string) error {
			if s, ok := c.(PresetModeSetter); ok {
				return s.SetPresetMode(ctx, m)
			}
			return entity.ErrNotImplemented
		})
	mode(ServiceSetFanMode, AttrFanMode, "fan", FeatureFanMode, Climate.FanModes,
		func(ctx context.Context, c Climate, m string) error {
			if s, ok := c.(FanModeSetter); ok {
				return s.SetFanMode(ctx, m)
			}
			return entity.ErrNotImplemented
		})
	mode(ServiceSetSwingMode, AttrSwingMode, "swing", FeatureSwingMode, Climate.SwingModes,
		func(ctx context.Context, c Climate, m string) error {
			if s, ok := c.(SwingModeSetter); ok {
				return s.SetSwingMode(ctx, m)
			}
			return entity.ErrNotImplemented
		})
	mode(ServiceSetSwingHorizontalMode, AttrSwingHorizontalMode, "horizontal_swing", FeatureSwingHorizontalMode,
		Climate.SwingHorizontalModes, func(ctx context.Context, c Climate, m string) error {
			if s, ok := c.(SwingHorizontalModeSetter); ok {
				return s.SetSwingHorizontalMode(ctx, m)
			}
			return entity.ErrNotImplemented
		})
	temp := feat(FeatureTargetTemperature, FeatureTargetTemperatureRange)
	temp.RawData = true
	temp.Before = schema.AtLeastOneKey(AttrTemperature, AttrTargetTempHigh, AttrTargetTempLow)
	temp.Fields = []schema.Field{
		f(schema.Exclusive(AttrTemperature, "temperature"), schema.CoerceFloat),
		f(schema.Inclusive(AttrTargetTempHigh, "temperature"), schema.CoerceFloat),
		f(schema.Inclusive(AttrTargetTempLow, "temperature"), schema.CoerceFloat),
		f(opt(AttrHVACMode), hvacMode),
	}
	reg(ServiceSetTemperature, temp, setTemperature)
	hum := feat(FeatureTargetHumidity)
	hum.RawData = true
	hum.Fields = []schema.Field{f(req(AttrHumidity), schema.CoerceInt)}
	reg(ServiceSetHumidity, hum, func(ctx context.Context, c Climate, d *pyval.Dict) error {
		v, _ := d.GetStr(AttrHumidity)
		return setHumidity(ctx, c, v.(int64))
	})
	return c
}

// modeArg is a mode argument: a string, or an HVACMode member's value.
func modeArg(d *pyval.Dict, key string) string {
	v, _ := d.GetStr(key)
	if e, ok := v.(pyval.StrEnum); ok {
		return e.Value
	}
	return pyval.Str(v)
}
