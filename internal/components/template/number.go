package templatecomp

import (
	"context"

	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// Number is StateNumberEntity.
type Number struct {
	number.Entity
	common
}

// numberBlocked are the number's _BLOCKED_ATTRIBUTES.
var numberBlocked = []string{number.AttrMin, number.AttrMax, number.AttrStep, number.AttrMode, "device_class"}

func newNumber(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string) *Number {
	n := &Number{}
	n.init(n, env, h, conf, number.Domain, numberBlocked, true, "state")
	n.Attr.UniqueID = uid
	n.Attr.ShouldPoll = entity.Set(false)
	get := func(k string) *string {
		v, _ := conf.GetStr(k)
		return optStr(v)
	}
	n.Attr.DeviceClass = entity.Set(get("device_class"))
	n.AttrNativeUnitOfMeasurement = entity.Set(get("unit_of_measurement"))
	step := number.DefaultStep
	n.AttrNativeStep = entity.Set(&step)
	n.AttrNativeMinValue = entity.Set(number.DefaultMinValue)
	n.AttrNativeMaxValue = entity.Set(number.DefaultMaxValue)
	n.setupStateTemplate("_attr_native_value", func(v any) any { return n.number("state", v) }, nil,
		func(v any) { n.AttrNativeValue = optFloat(v) })
	n.setupTemplate("step", "_attr_native_step", n.numberV("step"), func(v any) {
		n.AttrNativeStep = entity.Set(optFloat(v))
	})
	// shortcut: a min or max that renders no number is the default; HA
	// sets None (and set_value then fails).
	n.setupTemplate("min", "_attr_native_min_value", n.numberV("min"), func(v any) {
		n.AttrNativeMinValue = optValue(v)
	})
	n.setupTemplate("max", "_attr_native_max_value", n.numberV("max"), func(v any) {
		n.AttrNativeMaxValue = optValue(v)
	})
	n.scripts = scriptOptions(conf, "set_value")
	return n
}

func optFloat(v any) *float64 {
	f, ok := v.(float64)
	if !ok {
		return nil
	}
	return &f
}

func optValue(v any) entity.Opt[float64] {
	if f, ok := v.(float64); ok {
		return entity.Set(f)
	}
	return entity.Opt[float64]{}
}

// SetNativeValue implements number.ValueSetter (async_set_native_value).
func (n *Number) SetNativeValue(_ context.Context, v float64) error {
	var assumed bool
	n.Mutate(func() { assumed = n.assumedState })
	if assumed {
		entity.Apply(n, func() { n.AttrNativeValue = &v })
	}
	return n.runScript("set_value")
}

// AddedToHass implements entity.AddedToHass.
func (n *Number) AddedToHass(ctx context.Context) error {
	if err := n.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	n.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (n *Number) EntityIDChanged(string) { n.entityIDChanged() }
