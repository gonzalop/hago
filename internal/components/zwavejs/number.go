package zwavejs

import (
	"context"
	"math"
	"strconv"

	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

func buildNumberEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	switch info.PlatformHint {
	case "volume":
		return []entity.Entity{newVolumeNumberEntity(rt, info)}
	case "config_parameter":
		return []entity.Entity{newConfigParameterNumberEntity(rt, info)}
	default:
		return []entity.Entity{newZWaveNumberEntity(rt, info)}
	}
}

type zwaveNumberEntity struct {
	number.Entity
	zwaveBase

	targetValue   *client.Value
	isConfigParam bool
}

func newZWaveNumberEntity(rt *EntryRuntime, info *DiscoveryInfo) *zwaveNumberEntity {
	e := &zwaveNumberEntity{}
	e.initBase(&e.Base, rt, info)

	if info.PrimaryValue.Metadata.Writeable {
		e.targetValue = info.PrimaryValue
	} else {
		e.targetValue = e.getZWaveValue(client.StringKey(targetValueProperty), nil, nil, nil, true, false)
	}

	e.Attr.Name = entity.Str(e.generateName(nameOpts{
		includeValueName:   true,
		alternateValueName: info.PlatformHint,
	}))
	e.onValueUpdate = e.syncState
	e.syncState()
	return e
}

func newConfigParameterNumberEntity(rt *EntryRuntime, info *DiscoveryInfo) *zwaveNumberEntity {
	e := newZWaveNumberEntity(rt, info)
	e.isConfigParam = true
	e.Attr.EntityCategory = entity.Str("config")
	var extra []string
	if info.PrimaryValue.PropertyKeyName != "" {
		extra = []string{info.PrimaryValue.PropertyKeyName}
	}
	e.Attr.Name = entity.Str(e.generateName(nameOpts{
		alternateValueName: info.PrimaryValue.PropertyName,
		additionalInfo:     extra,
	}))
	e.syncState()
	return e
}

func (e *zwaveNumberEntity) syncState() {
	pv := e.primaryValue()
	minVal := 0.0
	if pv.Metadata.Min != nil {
		minVal = *pv.Metadata.Min
	}
	maxVal := 255.0
	if pv.Metadata.Max != nil {
		maxVal = *pv.Metadata.Max
	}

	var unit *string
	if pv.Metadata.Unit != "" {
		u := pv.Metadata.Unit
		unit = &u
	}

	var nativeVal *float64
	if pv.Value != nil {
		if f, ok := toFloat64(pv.Value); ok {
			nativeVal = &f
		}
	}

	var attrs *pyval.Dict
	if e.isConfigParam && len(pv.Metadata.States) > 0 {
		reserved := pyval.NewDict()
		for k, v := range pv.Metadata.States {
			if ik, err := strconv.Atoi(k); err == nil {
				_ = reserved.Set(int64(ik), v)
			}
		}
		attrs = pyval.NewDict()
		_ = attrs.Set(AttrReservedValues, reserved)
	}

	e.Mutate(func() {
		e.AttrNativeMinValue = entity.Set(minVal)
		e.AttrNativeMaxValue = entity.Set(maxVal)
		e.AttrNativeUnitOfMeasurement = entity.Set(unit)
		e.AttrNativeValue = nativeVal
		if e.isConfigParam {
			e.Attr.ExtraStateAttributes = entity.Set(attrs)
		}
	})
}

func (e *zwaveNumberEntity) Available() bool { return e.available() }

func (e *zwaveNumberEntity) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveNumberEntity) SetNativeValue(ctx context.Context, value float64) error {
	if e.targetValue == nil {
		return &core.HomeAssistantError{Msg: "Missing target value on device."}
	}
	return e.setValue(ctx, e.targetValue, value, nil)
}

type volumeNumberEntity struct {
	number.Entity
	zwaveBase

	correctionFactor float64
}

func newVolumeNumberEntity(rt *EntryRuntime, info *DiscoveryInfo) *volumeNumberEntity {
	e := &volumeNumberEntity{}
	e.initBase(&e.Base, rt, info)

	minVal := 0.0
	if info.PrimaryValue.Metadata.Min != nil {
		minVal = *info.PrimaryValue.Metadata.Min
	}
	maxVal := 100.0
	if info.PrimaryValue.Metadata.Max != nil {
		maxVal = *info.PrimaryValue.Metadata.Max
	}
	cf := maxVal - minVal
	if cf == 0 {
		cf = 1
	}
	e.correctionFactor = cf

	step := 0.01
	e.AttrNativeMinValue = entity.Set(0.0)
	e.AttrNativeMaxValue = entity.Set(1.0)
	e.AttrNativeStep = entity.Set(&step)
	e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	e.onValueUpdate = e.syncState
	e.syncState()
	return e
}

func (e *volumeNumberEntity) syncState() {
	pv := e.primaryValue()
	var nativeVal *float64
	if pv.Value != nil {
		if f, ok := toFloat64(pv.Value); ok {
			v := f / e.correctionFactor
			nativeVal = &v
		}
	}
	e.Mutate(func() {
		e.AttrNativeValue = nativeVal
	})
}

func (e *volumeNumberEntity) Available() bool { return e.available() }

func (e *volumeNumberEntity) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *volumeNumberEntity) SetNativeValue(ctx context.Context, value float64) error {
	return e.setValue(ctx, e.primaryValue(), int(math.Round(value*e.correctionFactor)), nil)
}
