// Package inputnumber is the input_number helper: numbers the user sets
// with a slider or a box, kept in the input_number storage collection.
package inputnumber

import (
	"context"
	"log/slog"
	"sort"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
)

// Domain is the component's domain.
const Domain = "input_number"

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Required("min"), schema.CoerceFloat),
	schema.F(schema.Required("max"), schema.CoerceFloat),
	schema.F(schema.Optional("initial"), schema.CoerceFloat),
	schema.F(schema.Default("step", int64(1)), schema.All(schema.CoerceFloat, schema.Range(schema.RangeOpts{Min: 1e-9}))),
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Optional("unit_of_measurement"), schema.String),
	schema.F(schema.Optional("device_class"), number.DeviceClassesSchema),
	schema.F(schema.Default("mode", number.ModeSlider), schema.In(number.ModeBox, number.ModeSlider)),
}

func num(d *pyval.Dict, k string) float64 {
	v, _ := d.GetStr(k)
	f, _ := v.(float64)
	return f
}

// validate is _cv_input_number.
func validate(v any) (any, error) {
	cfg := v.(*pyval.Dict)
	minimum, maximum := num(cfg, "min"), num(cfg, "max")
	if minimum >= maximum {
		return nil, schema.Errorf("Maximum (" + pyval.Str(minimum) + ") is not greater than minimum (" + pyval.Str(maximum) + ")")
	}
	if s, ok := cfg.GetStr("initial"); ok && s != nil {
		if state := s.(float64); state < minimum || state > maximum {
			return nil, schema.Errorf("Initial value " + pyval.Str(state) + " not in range " + pyval.Str(minimum) + "-" + pyval.Str(maximum))
		}
	}
	dc, _ := cfg.GetStr("device_class")
	dcs, ok := pyval.AsStr(dc)
	if !ok {
		return cfg, nil
	}
	units, ok := number.DeviceClassUnits[dcs]
	if !ok {
		return cfg, nil
	}
	unit, _ := cfg.GetStr("unit_of_measurement")
	us, isStr := unit.(string)
	names := make([]string, 0, len(units))
	for _, u := range units {
		if (u == nil && unit == nil) || (u != nil && isStr && *u == us) {
			return cfg, nil
		}
		if u == nil || *u == "" {
			names = append(names, "no unit")
		} else {
			names = append(names, *u)
		}
	}
	sort.Strings(names)
	l := pyval.NewList()
	for _, n := range names {
		l.Items = append(l.Items, n)
	}
	return nil, schema.Errorf("Unit of measurement '" + pyval.Str(unit) + "' is not valid for device class '" + dcs +
		"'; expected one of " + pyval.Repr(l))
}

// yamlItem is the value schema of CONFIG_SCHEMA.
var yamlItem = schema.All(schema.NewDict(schema.PreventExtra, collection.YAMLFields(storageFields)...).Validate, validate)

// InputNumber is an input_number entity.
type InputNumber struct {
	number.RestoreEntity
	editable bool
	initial  *float64
}

func optFloat(d *pyval.Dict, k string) *float64 {
	if v, ok := d.GetStr(k); ok && v != nil {
		f := v.(float64)
		return &f
	}
	return nil
}

func newInputNumber(config *pyval.Dict, editable bool) collection.Entity {
	e := &InputNumber{editable: editable, initial: optFloat(config, "initial")}
	if e.initial != nil {
		v := *e.initial
		e.AttrNativeValue = &v
	}
	e.applyConfig(config)
	return e
}

// applyConfig is _update_config_attributes.
func (e *InputNumber) applyConfig(config *pyval.Dict) {
	collection.HelperAttrs(&e.Base, config, e.editable)
	mode, _ := config.GetStr("mode")
	e.AttrMode = entity.Set(pyval.Str(mode))
	e.AttrNativeMinValue = entity.Set(num(config, "min"))
	e.AttrNativeMaxValue = entity.Set(num(config, "max"))
	e.AttrNativeStep = entity.Set(optFloat(config, "step"))
	e.AttrNativeUnitOfMeasurement = entity.Set(optStr(config, "unit_of_measurement"))
	e.Attr.DeviceClass = entity.Set(optStr(config, "device_class"))
	var initial any
	if e.initial != nil {
		initial = *e.initial
	}
	e.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf("initial", initial, "editable", e.editable))
}

func optStr(d *pyval.Dict, k string) *string {
	if v, ok := d.GetStr(k); ok && v != nil {
		s := pyval.Str(v)
		return &s
	}
	return nil
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *InputNumber) UnrecordedAttributes() []string {
	return append(e.RestoreEntity.UnrecordedAttributes(), "editable")
}

// AddedToHass restores the last value, or the minimum, unless the config
// sets an initial value.
func (e *InputNumber) AddedToHass(ctx context.Context) error {
	if err := e.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}
	var restore bool
	e.Mutate(func() { restore = e.AttrNativeValue == nil })
	if !restore {
		return nil
	}
	var value *float64
	if d := e.LastNumberData(); d != nil {
		value = d.NativeValue
	} else if st := e.LastState(); st != nil {
		if f, err := pyval.ParseFloat(st.State); err == nil {
			value = &f
		}
	}
	e.Mutate(func() {
		minV, maxV := e.NativeMinValue(), e.NativeMaxValue()
		if value != nil && minV <= *value && *value <= maxV {
			e.AttrNativeValue = value
		} else {
			e.AttrNativeValue = &minV
		}
	})
	return nil
}

// SetNativeValue implements number.ValueSetter.
func (e *InputNumber) SetNativeValue(_ context.Context, v float64) error {
	entity.Apply(e, func() { e.AttrNativeValue = &v })
	return nil
}

// pyMin and pyMax are Python's min(a, b) and max(a, b).
func pyMin(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

func pyMax(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// step is async_increment (sign 1) and async_decrement (sign -1).
func (e *InputNumber) step(sign float64) {
	entity.Apply(e, func() {
		v := *e.AttrNativeValue + sign**e.NativeStep()
		if sign > 0 {
			v = pyMin(v, e.NativeMaxValue())
		} else {
			v = pyMax(v, e.NativeMinValue())
		}
		e.AttrNativeValue = &v
	})
}

// UpdateConfig implements collection.Entity.
func (e *InputNumber) UpdateConfig(config *pyval.Dict) {
	e.Mutate(func() { e.applyConfig(config) })
	if e.RegistryEntry() != nil {
		e.RegistryEntryUpdated()
	}
	var clamp bool
	e.Mutate(func() { clamp = e.AttrNativeValue != nil })
	if !clamp {
		return
	}
	entity.Apply(e, func() {
		v := pyMax(pyMin(*e.AttrNativeValue, e.NativeMaxValue()), e.NativeMinValue())
		e.AttrNativeValue = &v
	})
}

// setValue is _async_set_value: value is in the unit of the state.
func setValue(ctx context.Context, en entity.Entity, call *core.ServiceCall) (any, error) {
	e, ok := en.(*InputNumber)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	raw, _ := call.Data.GetStr("value")
	value, _ := raw.(float64)
	var native float64
	var err error
	e.Mutate(func() {
		var minV, maxV float64
		if minV, err = e.MinValue(); err != nil {
			return
		}
		if maxV, err = e.MaxValue(); err != nil {
			return
		}
		if value < minV || value > maxV {
			err = schema.Errorf("Invalid value for " + e.EntityID() + ": " + pyval.Str(value) + " (range " +
				pyval.Str(minV) + " - " + pyval.Str(maxV) + ")")
			return
		}
		if native, err = e.ConvertToNativeValue(value); err != nil {
			return
		}
		native = pyMin(pyMax(native, e.NativeMinValue()), e.NativeMaxValue())
	})
	if err != nil {
		return nil, err
	}
	return nil, e.SetNativeValue(ctx, native)
}

// loadData is _async_load_data: it drops the initial value a past
// frontend bug added to every input number.
func loadData(s *storage.Store) (any, error) {
	raw, err := s.Load()
	if d, ok := raw.(*pyval.Dict); ok && err == nil {
		items, _ := d.GetStr("items")
		if l, ok := items.(*pyval.List); ok {
			for _, x := range l.Items {
				if item, ok := x.(*pyval.Dict); ok {
					item.Delete("initial")
				}
			}
		}
	}
	return raw, err
}

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, _ *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem)(c.Data)
}

// Setup sets up the component (async_setup).
func Setup(env collection.Env) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.All(schema.NewDict(schema.PreventExtra, storageFields...).Validate, validate))
	hooks.LoadData = loadData
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 1, Hooks: hooks, Fields: storageFields,
		Item: yamlItem, Create: newInputNumber})
	if comp == nil {
		return nil, err
	}
	comp.RegisterEntityService("set_value", entity.Service{
		Fields: []schema.Field{schema.F(schema.Required("value"), schema.CoerceFloat)},
		Func:   setValue,
	})
	for _, s := range []struct {
		name string
		sign float64
	}{{"increment", 1}, {"decrement", -1}} {
		comp.RegisterEntityService(s.name, entity.Service{
			Func: func(_ context.Context, en entity.Entity, _ *core.ServiceCall) (any, error) {
				e, ok := en.(*InputNumber)
				if !ok {
					return nil, entity.ErrNotImplemented
				}
				e.step(s.sign)
				return nil, nil
			},
		})
	}
	return coll, nil
}
