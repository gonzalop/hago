package templatecomp

import (
	"context"
	"math/big"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Sensor is StateSensorEntity.
type Sensor struct {
	sensor.Entity
	common
}

func newSensor(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string) *Sensor {
	s := &Sensor{}
	s.init(s, env, h, conf, sensor.Domain, nil, false, "state")
	s.Attr.UniqueID = uid
	s.Attr.ShouldPoll = entity.Set(false)
	get := func(k string) *string {
		v, _ := conf.GetStr(k)
		return optStr(v)
	}
	s.AttrNativeUnitOfMeasurement = entity.Set(get("unit_of_measurement"))
	s.Attr.DeviceClass = entity.Set(get("device_class"))
	s.AttrStateClass = entity.Set(get("state_class"))
	s.AttrLastReset = entity.Set[*pyval.DateTime](nil)
	s.setupStateTemplate("_attr_native_value", s.validateState, nil, func(v any) { s.AttrNativeValue = v })
	s.setupTemplate("last_reset", "_attr_last_reset", func(v any) (any, error) {
		return s.validateDatetime("last_reset", sensor.DeviceClassTimestamp, false, v), nil
	}, func(v any) {
		dt, _ := v.(pyval.DateTime)
		if v == nil {
			s.AttrLastReset = entity.Set[*pyval.DateTime](nil)
			return
		}
		s.AttrLastReset = entity.Set(&dt)
	})
	return s
}

// validateState is AbstractTemplateSensor._validate_state.
func (s *Sensor) validateState(res any) any {
	if s.NumericStateExpected() {
		switch res.(type) {
		case int64, float64, *big.Int:
			return res
		}
		return s.number("state", res)
	}
	dc := s.DeviceClass()
	if res == nil || dc == nil || (*dc != sensor.DeviceClassDate && *dc != sensor.DeviceClassTimestamp && *dc != sensor.DeviceClassUptime) {
		return res
	}
	return s.validateDatetime("state", *dc, true, res)
}

// number is tcv.number with no bounds, returning a float.
func (s *Sensor) number(attribute string, res any) any {
	const msg = "expected a number"
	if res == nil {
		return nil
	}
	if _, ok := res.(bool); ok {
		s.logResultError(attribute, res, msg)
		return nil
	}
	v, err := schema.CoerceFloat(res)
	if err != nil {
		s.logResultError(attribute, res, msg)
		return nil
	}
	return v
}

// validateDatetime is validate_datetime.
func (s *Sensor) validateDatetime(attribute, resolveAs string, requireTZ bool, res any) any {
	if resolveAs == sensor.DeviceClassTimestamp || resolveAs == sensor.DeviceClassUptime {
		if dt, ok := res.(pyval.DateTime); ok {
			return dt
		}
		dt, ok := dtutil.ParseDatetime(pyval.Str(res))
		if !ok {
			s.logResultError(attribute, res, "expected a valid timestamp")
			return nil
		}
		if requireTZ && dt.Naive() {
			s.logResultError(attribute, res, "expected a valid timestamp with a timezone")
			return nil
		}
		return dt
	}
	if d, ok := dtutil.ParseDate(pyval.Str(res)); ok {
		return d
	}
	s.logResultError(attribute, res, "expected a valid date")
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (s *Sensor) AddedToHass(context.Context) error {
	s.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (s *Sensor) EntityIDChanged(string) { s.entityIDChanged() }
