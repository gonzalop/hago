// Package number is the number domain (homeassistant/components/number):
// entities holding a numeric value that can be set, with unit conversion.
package number

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// Description is NumberEntityDescription.
type Description struct {
	entity.Description
	Mode                    *string
	NativeMaxValue          *float64
	NativeMinValue          *float64
	NativeStep              *float64
	NativeUnitOfMeasurement *string
}

// Properties are the number properties an integration may override by
// defining the method on its own type.
type Properties interface {
	NativeMinValue() float64
	NativeMaxValue() float64
	NativeStep() *float64
	Mode() string
	NativeUnitOfMeasurement() *string
	NativeValue() *float64
}

// ValueSetter is async_set_native_value.
type ValueSetter interface {
	SetNativeValue(ctx context.Context, value float64) error
}

// PyClasser names an entity's Python class in log messages (type(self));
// the default is the Go type.
type PyClasser interface{ PyClass() string }

// Entity is the base of number entities (NumberEntity). Set the Attr
// fields (or the description), or override the Properties methods, and
// implement ValueSetter. Integrations overriding AddedToHass or
// RegistryEntryUpdated must call the Entity's method first (super()).
type Entity struct {
	entity.Base
	// EntityDescription is the number description; set it with
	// SetDescription.
	EntityDescription *Description

	AttrMode                    entity.Opt[string]
	AttrNativeMaxValue          entity.Opt[float64]
	AttrNativeMinValue          entity.Opt[float64]
	AttrNativeStep              entity.Opt[*float64]
	AttrNativeUnitOfMeasurement entity.Opt[*string]
	AttrNativeValue             *float64

	// Guarded by the attribute lock.
	invalidUnitReported bool
	optionUnit          *string
}

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

func (e *Entity) self() entity.Entity {
	if s := e.Self(); s != nil {
		return s
	}
	return e
}

func (e *Entity) props() Properties {
	if s, ok := e.Self().(Properties); ok {
		return s
	}
	return e
}

func (e *Entity) deviceClass() *string { return e.self().DeviceClass() }

// NativeMinValue implements Properties.
func (e *Entity) NativeMinValue() float64 {
	if v, ok := e.AttrNativeMinValue.Get(); ok {
		return v
	}
	if e.EntityDescription != nil && e.EntityDescription.NativeMinValue != nil {
		return *e.EntityDescription.NativeMinValue
	}
	return DefaultMinValue
}

// NativeMaxValue implements Properties.
func (e *Entity) NativeMaxValue() float64 {
	if v, ok := e.AttrNativeMaxValue.Get(); ok {
		return v
	}
	if e.EntityDescription != nil && e.EntityDescription.NativeMaxValue != nil {
		return *e.EntityDescription.NativeMaxValue
	}
	return DefaultMaxValue
}

// NativeStep implements Properties.
func (e *Entity) NativeStep() *float64 {
	if v, ok := e.AttrNativeStep.Get(); ok {
		return v
	}
	if e.EntityDescription != nil && e.EntityDescription.NativeStep != nil {
		return e.EntityDescription.NativeStep
	}
	return nil
}

// Mode implements Properties.
func (e *Entity) Mode() string {
	if v, ok := e.AttrMode.Get(); ok {
		return v
	}
	if e.EntityDescription != nil && e.EntityDescription.Mode != nil {
		return *e.EntityDescription.Mode
	}
	return ModeAuto
}

// NativeUnitOfMeasurement implements Properties.
func (e *Entity) NativeUnitOfMeasurement() *string {
	if v, ok := e.AttrNativeUnitOfMeasurement.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.NativeUnitOfMeasurement
	}
	return nil
}

// NativeValue implements Properties.
func (e *Entity) NativeValue() *float64 { return e.AttrNativeValue }

// DefaultToDeviceClassName implements entity.DeviceClassNamer.
func (e *Entity) DefaultToDeviceClassName() bool { return e.deviceClass() != nil }

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string {
	return []string{AttrMin, AttrMax, AttrStep, AttrMode}
}

func (e *Entity) nativeCompat(p Properties) *string {
	n := p.NativeUnitOfMeasurement()
	if n != nil {
		if v, ok := AmbiguousUnits[*n]; ok {
			return &v
		}
	}
	return n
}

// UnitOfMeasurement implements entity.Entity: the unit after conversion.
func (e *Entity) UnitOfMeasurement() *string {
	if e.optionUnit != nil && *e.optionUnit != "" {
		return e.optionUnit
	}
	native := e.nativeCompat(e.props())
	if native != nil && (*native == units.TemperatureCelsius || *native == units.TemperatureFahrenheit) {
		if dc := e.deviceClass(); dc != nil && *dc == DeviceClassTemperature {
			sys := units.Metric
			if h := e.Hass(); h != nil {
				sys = units.For(h)
			}
			t := sys.Temperature
			return &t
		}
	}
	return native
}

func converterFor(dc *string) *units.Converter {
	if dc == nil {
		return nil
	}
	return UnitConverters[*dc]
}

func eqStr(a, b *string) bool { return a == b || (a != nil && b != nil && *a == *b) }

// FloorDecimal is floor_decimal: the floor of v with precision decimals.
func FloorDecimal(v float64, precision int) float64 {
	f := math.Pow10(precision)
	return math.Floor(v*f) / f
}

// CeilDecimal is ceil_decimal: the ceiling of v with precision decimals.
func CeilDecimal(v float64, precision int) float64 {
	f := math.Pow10(precision)
	return math.Ceil(v*f) / f
}

// errOverflow is math.floor/ceil of an infinity.
var errOverflow = pyval.Errorf("OverflowError", "cannot convert float infinity to integer")

// convertToStateValue is _convert_to_state_value; method is floor, ceil
// or round (to precision decimals).
func (e *Entity) convertToStateValue(v float64, method string) (float64, error) {
	c := converterFor(e.deviceClass())
	if c == nil {
		return v, nil
	}
	native := e.nativeCompat(e.props())
	unit := e.UnitOfMeasurement()
	if eqStr(native, unit) {
		return v, nil
	}
	s := pyval.Str(v)
	prec := 0
	if i := strings.Index(s, "."); i >= 0 {
		prec = len(s) - i - 1
	}
	fn, err := c.Factory(native, unit)
	if err != nil {
		// HA suppresses ValueError during unit conversion and returns the raw value.
		return v, nil
	}
	nv, err := fn(v)
	if err != nil {
		if errors.Is(err, units.ErrZeroDivision) {
			return 0, err
		}
		return v, nil
	}
	switch method {
	case "round":
		return pyval.Round(nv, prec), nil
	}
	if math.IsNaN(nv) {
		// math.floor(nan) raises ValueError, which HA suppresses.
		return v, nil
	}
	if math.IsInf(nv, 0) {
		return 0, errOverflow
	}
	if method == "floor" {
		return FloorDecimal(nv, prec), nil
	}
	return CeilDecimal(nv, prec), nil
}

// calculateStep is _calculate_step.
func (e *Entity) calculateStep(minV, maxV float64) float64 {
	if s := e.props().NativeStep(); s != nil {
		return *s
	}
	step := DefaultStep
	r := math.Abs(maxV - minV)
	if r != 0 {
		for r <= step {
			step /= 10.0
		}
	}
	return step
}

// MinValue is min_value: the minimum in the displayed unit.
func (e *Entity) MinValue() (float64, error) {
	return e.convertToStateValue(e.props().NativeMinValue(), "floor")
}

// MaxValue is max_value: the maximum in the displayed unit.
func (e *Entity) MaxValue() (float64, error) {
	return e.convertToStateValue(e.props().NativeMaxValue(), "ceil")
}

// Step is step: the increment in the displayed unit.
func (e *Entity) Step() (float64, error) {
	minV, err := e.MinValue()
	if err != nil {
		return 0, err
	}
	maxV, err := e.MaxValue()
	if err != nil {
		return 0, err
	}
	return e.calculateStep(minV, maxV), nil
}

// CapabilityAttributes implements entity.Entity: min, max, step and mode.
// A conversion error (which HA raises from here) is returned by State,
// which fails the write.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	minV, err := e.MinValue()
	if err != nil {
		return nil
	}
	maxV, err := e.MaxValue()
	if err != nil {
		return nil
	}
	return pyval.DictOf(AttrMin, minV, AttrMax, maxV, AttrStep, e.calculateStep(minV, maxV), AttrMode, e.props().Mode())
}

// Value is value: the native value converted to the displayed unit.
func (e *Entity) Value() (*float64, error) {
	nv := e.props().NativeValue()
	if nv == nil {
		return nil, nil
	}
	v, err := e.convertToStateValue(*nv, "round")
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// State implements entity.Entity.
func (e *Entity) State() any {
	// capability_attributes runs (and raises) first.
	if _, err := e.Step(); err != nil {
		return &entity.StateError{Err: err}
	}
	if !e.invalidUnitReported {
		e.validateUnitOfMeasurement()
	}
	v, err := e.Value()
	if err != nil {
		return &entity.StateError{Err: err}
	}
	if v == nil {
		return nil
	}
	return *v
}

func (e *Entity) pyClass() string {
	s := e.self()
	if c, ok := s.(PyClasser); ok {
		return c.PyClass()
	}
	return fmt.Sprintf("<class '%T'>", s)
}

// validateUnitOfMeasurement is _validate_unit_of_measurement.
func (e *Entity) validateUnitOfMeasurement() {
	dc := e.deviceClass()
	if dc == nil {
		return
	}
	us, ok := DeviceClassUnits[*dc]
	if !ok {
		return
	}
	native := e.nativeCompat(e.props())
	for _, u := range us {
		if eqStr(u, native) {
			return
		}
	}
	e.invalidUnitReported = true
	names := make([]string, 0, len(us))
	for _, u := range us {
		if u == nil || *u == "" {
			names = append(names, "no unit of measurement")
		} else {
			names = append(names, *u)
		}
	}
	sort.Strings(names)
	l := pyval.NewList()
	for _, n := range names {
		l.Items = append(l.Items, n)
	}
	tracker := "https://github.com/home-assistant/core/issues?q=is%3Aopen+is%3Aissue"
	if p := e.Platform(); p != nil {
		tracker += "+label%3A%22integration%3A+" + p.PlatformName() + "%22"
	}
	if h := e.Hass(); h != nil {
		h.Log.Warn(fmt.Sprintf("Entity %s (%s) is using native unit of measurement '%s' which is not a valid unit for the device class ('%s') it is using; expected one of %s. This will stop working in Home Assistant 2027.5. Please update your configuration if your entity is manually configured, otherwise create a bug report at %s",
			e.EntityID(), e.pyClass(), units.Str(native), *dc, pyval.Repr(l), tracker), "logger", "homeassistant.components."+Domain)
	}
}

// ConvertToNativeValue is convert_to_native_value: a value in the
// displayed unit converted to the native unit.
func (e *Entity) ConvertToNativeValue(v float64) (float64, error) {
	c := converterFor(e.deviceClass())
	if c == nil {
		return v, nil
	}
	native := e.nativeCompat(e.props())
	unit := e.UnitOfMeasurement()
	if eqStr(native, unit) {
		return v, nil
	}
	fn, err := c.Factory(unit, native)
	if err != nil {
		return 0, err
	}
	return fn(v)
}

// AddedToHass implements entity.AddedToHass (async_internal_added_to_hass).
func (e *Entity) AddedToHass(context.Context) error {
	if e.RegistryEntry() != nil {
		e.RegistryEntryUpdated()
	}
	return nil
}

// RegistryEntryUpdated implements entity.RegistryEntryUpdated: reads the
// unit_of_measurement option.
func (e *Entity) RegistryEntryUpdated() {
	entry := e.RegistryEntry()
	e.Mutate(func() { e.optionUnit = e.customUnit(entry) })
}

func (e *Entity) customUnit(entry *registry.EntityEntry) *string {
	if entry == nil || entry.Options == nil {
		return nil
	}
	raw, _ := entry.Options.GetStr(Domain)
	no, ok := raw.(*pyval.Dict)
	if !ok || no.Len() == 0 {
		return nil
	}
	cu, _ := no.GetStr("unit_of_measurement")
	custom, ok := cu.(string)
	if !ok || custom == "" {
		return nil
	}
	c := converterFor(e.deviceClass())
	if c == nil || !c.IsValid(e.nativeCompat(e.props())) || !c.IsValid(&custom) {
		return nil
	}
	return &custom
}

// Setup creates the number component and registers set_value
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceSetValue, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrValue), schema.CoerceFloat)},
		Func:   setValue,
	})
	return c
}

// numberEntity is implemented by entities embedding Entity.
type numberEntity interface {
	entity.Entity
	numberBase() *Entity
}

func (e *Entity) numberBase() *Entity { return e }

// pyMax and pyMin are Python's max(a, b) and min(a, b).
func pyMax(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

func pyMin(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

// setValue is _async_set_value.
func setValue(ctx context.Context, en entity.Entity, call *core.ServiceCall) (any, error) {
	ne, ok := en.(numberEntity)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	e := ne.numberBase()
	raw, _ := call.Data.GetStr(AttrValue)
	value, _ := raw.(float64)
	var minV, maxV, native, nmin, nmax float64
	var err error
	e.Mutate(func() {
		if minV, err = e.MinValue(); err != nil {
			return
		}
		if maxV, err = e.MaxValue(); err != nil {
			return
		}
		if value < minV || value > maxV {
			return
		}
		native, err = e.ConvertToNativeValue(value)
		p := e.props()
		nmin, nmax = p.NativeMinValue(), p.NativeMaxValue()
	})
	if err != nil {
		return nil, err
	}
	if value < minV || value > maxV {
		return nil, &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "out_of_range",
			Placeholders: map[string]string{
				"value":     pyval.Str(value),
				"entity_id": e.EntityID(),
				"min_value": pyval.Str(minV),
				"max_value": pyval.Str(maxV),
			},
		}
	}
	native = pyMin(pyMax(native, nmin), nmax)
	if s, ok := en.(ValueSetter); ok {
		return nil, s.SetNativeValue(ctx, native)
	}
	return nil, entity.ErrNotImplemented
}
