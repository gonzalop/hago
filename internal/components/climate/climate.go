// Package climate is the climate domain (homeassistant/components/climate):
// thermostats and HVAC units with an HVAC mode, temperatures shown in the
// configured unit system, target humidity, fan, swing and preset modes,
// and their services.
//
// shortcut: no RestoreClimate, intents, reproduce_state, conditions,
// triggers, device automations or significant_change; the deprecated
// non-native temperature properties are not migrated.
package climate

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
)

// Domain is the climate domain.
const Domain = "climate"

// ScanInterval is the polling interval of climate platforms.
const ScanInterval = 60 * time.Second

// Defaults of the temperature (°C) and humidity ranges.
const (
	DefaultMinTemp     = 7
	DefaultMaxTemp     = 35
	DefaultMinHumidity = 30
	DefaultMaxHumidity = 99
)

// Precisions (PRECISION_*).
const (
	PrecisionWhole  = 1.0
	PrecisionHalves = 0.5
	PrecisionTenths = 0.1
)

// HVAC modes (HVACMode).
const (
	HVACOff      = "off"
	HVACHeat     = "heat"
	HVACCool     = "cool"
	HVACHeatCool = "heat_cool"
	HVACAuto     = "auto"
	HVACDry      = "dry"
	HVACFanOnly  = "fan_only"
)

// HVACModes are HVACMode's values.
var HVACModes = []string{HVACOff, HVACHeat, HVACCool, HVACHeatCool, HVACAuto, HVACDry, HVACFanOnly}

// HVACActions are HVACAction's values.
var HVACActions = []string{"cooling", "defrosting", "drying", "fan", "heating", "idle", "off", "preheating"}

// Modes used as defaults by integrations.
const (
	PresetNone = "none"
	FanAuto    = "auto"
	FanLow     = "low"
	FanMedium  = "medium"
	FanHigh    = "high"
	SwingOn    = "on"
	SwingOff   = "off"
)

// Features (ClimateEntityFeature).
const (
	FeatureTargetTemperature      int64 = 1
	FeatureTargetTemperatureRange int64 = 2
	FeatureTargetHumidity         int64 = 4
	FeatureFanMode                int64 = 8
	FeaturePresetMode             int64 = 16
	FeatureSwingMode              int64 = 32
	FeatureTurnOff                int64 = 128
	FeatureTurnOn                 int64 = 256
	FeatureSwingHorizontalMode    int64 = 512
)

// Capability attributes (ClimateEntityCapabilityAttribute).
const (
	AttrHVACModes            = "hvac_modes"
	AttrMinTemp              = "min_temp"
	AttrMaxTemp              = "max_temp"
	AttrTargetTempStep       = "target_temp_step"
	AttrMinHumidity          = "min_humidity"
	AttrMaxHumidity          = "max_humidity"
	AttrTargetHumidityStep   = "target_humidity_step"
	AttrFanModes             = "fan_modes"
	AttrPresetModes          = "preset_modes"
	AttrSwingModes           = "swing_modes"
	AttrSwingHorizontalModes = "swing_horizontal_modes"
	AttrTemperatureUnit      = "temperature_unit"
)

// State attributes (ClimateEntityStateAttribute) and service arguments.
const (
	AttrCurrentTemperature  = "current_temperature"
	AttrTemperature         = "temperature"
	AttrTargetTempHigh      = "target_temp_high"
	AttrTargetTempLow       = "target_temp_low"
	AttrCurrentHumidity     = "current_humidity"
	AttrHumidity            = "humidity"
	AttrFanMode             = "fan_mode"
	AttrHVACAction          = "hvac_action"
	AttrHVACMode            = "hvac_mode"
	AttrPresetMode          = "preset_mode"
	AttrSwingMode           = "swing_mode"
	AttrSwingHorizontalMode = "swing_horizontal_mode"
)

// Services (ClimateService).
const (
	ServiceSetFanMode             = "set_fan_mode"
	ServiceSetHumidity            = "set_humidity"
	ServiceSetHVACMode            = "set_hvac_mode"
	ServiceSetPresetMode          = "set_preset_mode"
	ServiceSetSwingHorizontalMode = "set_swing_horizontal_mode"
	ServiceSetSwingMode           = "set_swing_mode"
	ServiceSetTemperature         = "set_temperature"
)

var unrecorded = []string{AttrHVACModes, AttrFanModes, AttrSwingModes, AttrMinTemp, AttrMaxTemp,
	AttrMinHumidity, AttrMaxHumidity, AttrTargetHumidityStep, AttrTargetTempStep, AttrPresetModes}

// Climate is a climate entity: Entity's properties, which an integration
// overrides by defining the method on its own type. Every property is read
// under the entity's attribute lock. Humidities are Python numbers (int64
// or float64) or nil.
type Climate interface {
	entity.Entity
	// ClimateEntity returns the embedded Entity.
	ClimateEntity() *Entity
	NativeTemperatureUnit() string
	Precision() float64
	CurrentHumidity() any
	TargetHumidity() any
	HVACMode() *string
	HVACModes() []string
	HVACAction() *string
	NativeCurrentTemperature() *float64
	NativeTargetTemperature() *float64
	TargetTemperatureStep() *float64
	NativeTargetTemperatureHigh() *float64
	NativeTargetTemperatureLow() *float64
	PresetMode() *string
	PresetModes() []string
	FanMode() *string
	FanModes() []string
	SwingMode() *string
	SwingModes() []string
	SwingHorizontalMode() *string
	SwingHorizontalModes() []string
	MinTemp() float64
	MaxTemp() float64
	MinHumidity() float64
	MaxHumidity() float64
	TargetHumidityStep() *int64
}

// Climate entity methods; without one the service fails with
// NotImplementedError, except for the turn_on/turn_off/toggle fallbacks.
type (
	// TemperatureSetter is async_set_temperature. kwargs holds the
	// service data with the temperatures converted to the native unit.
	TemperatureSetter interface {
		SetTemperature(ctx context.Context, kwargs *pyval.Dict) error
	}
	// HumiditySetter is async_set_humidity.
	HumiditySetter interface {
		SetHumidity(ctx context.Context, humidity int64) error
	}
	// FanModeSetter is async_set_fan_mode.
	FanModeSetter interface {
		SetFanMode(ctx context.Context, mode string) error
	}
	// HVACModeSetter is async_set_hvac_mode.
	HVACModeSetter interface {
		SetHVACMode(ctx context.Context, mode string) error
	}
	// SwingModeSetter is async_set_swing_mode.
	SwingModeSetter interface {
		SetSwingMode(ctx context.Context, mode string) error
	}
	// SwingHorizontalModeSetter is async_set_swing_horizontal_mode.
	SwingHorizontalModeSetter interface {
		SetSwingHorizontalMode(ctx context.Context, mode string) error
	}
	// PresetModeSetter is async_set_preset_mode.
	PresetModeSetter interface {
		SetPresetMode(ctx context.Context, mode string) error
	}
	// TurnOner overrides async_turn_on; DefaultTurnOn is the fallback.
	TurnOner interface {
		TurnOn(ctx context.Context) error
	}
	// TurnOffer overrides async_turn_off; DefaultTurnOff is the fallback.
	TurnOffer interface {
		TurnOff(ctx context.Context) error
	}
	// Toggler overrides async_toggle.
	Toggler interface {
		Toggle(ctx context.Context) error
	}
)

// Entity is the base of climate entities (ClimateEntity). Embed it, set
// the Attr fields (or override the Climate methods) and implement the
// method interfaces of the supported features.
type Entity struct {
	entity.Base
	// AttrNativeTemperatureUnit is required; empty is the system unit.
	AttrNativeTemperatureUnit string
	// AttrPrecision unset is tenths with °C as the system unit, else whole.
	AttrPrecision       entity.Opt[float64]
	AttrCurrentHumidity any
	AttrTargetHumidity  any
	AttrHVACMode        *string
	AttrHVACModes       []string
	AttrHVACAction      *string

	AttrNativeCurrentTemperature    *float64
	AttrNativeTargetTemperature     *float64
	AttrTargetTemperatureStep       *float64
	AttrNativeTargetTemperatureHigh *float64
	AttrNativeTargetTemperatureLow  *float64

	AttrPresetMode           *string
	AttrPresetModes          []string
	AttrFanMode              *string
	AttrFanModes             []string
	AttrSwingMode            *string
	AttrSwingModes           []string
	AttrSwingHorizontalMode  *string
	AttrSwingHorizontalModes []string

	// AttrMinTemp and AttrMaxTemp unset are the defaults converted from °C.
	AttrMinTemp entity.Opt[float64]
	AttrMaxTemp entity.Opt[float64]
	// AttrMinHumidity and AttrMaxHumidity unset are 30 and 99.
	AttrMinHumidity        entity.Opt[float64]
	AttrMaxHumidity        entity.Opt[float64]
	AttrTargetHumidityStep *int64
}

var _ Climate = (*Entity)(nil)

// ClimateEntity implements Climate.
func (e *Entity) ClimateEntity() *Entity { return e }

func (e *Entity) self() Climate {
	if v, ok := e.Self().(Climate); ok && v.ClimateEntity() == e {
		return v
	}
	return e
}

func (e *Entity) systemUnit() string {
	if h := e.Hass(); h != nil {
		return units.For(h).Temperature
	}
	return units.Metric.Temperature
}

// NativeTemperatureUnit implements Climate.
//
// shortcut: HA raises AttributeError when the unit is not set.
func (e *Entity) NativeTemperatureUnit() string {
	if e.AttrNativeTemperatureUnit == "" {
		return e.systemUnit()
	}
	return e.AttrNativeTemperatureUnit
}

// Precision implements Climate.
func (e *Entity) Precision() float64 {
	if v, ok := e.AttrPrecision.Get(); ok {
		return v
	}
	if e.systemUnit() == units.TemperatureCelsius {
		return PrecisionTenths
	}
	return PrecisionWhole
}

// CurrentHumidity implements Climate.
func (e *Entity) CurrentHumidity() any { return e.AttrCurrentHumidity }

// TargetHumidity implements Climate.
func (e *Entity) TargetHumidity() any { return e.AttrTargetHumidity }

// HVACMode implements Climate.
func (e *Entity) HVACMode() *string { return e.AttrHVACMode }

// HVACModes implements Climate.
func (e *Entity) HVACModes() []string { return e.AttrHVACModes }

// HVACAction implements Climate.
func (e *Entity) HVACAction() *string { return e.AttrHVACAction }

// NativeCurrentTemperature implements Climate.
func (e *Entity) NativeCurrentTemperature() *float64 { return e.AttrNativeCurrentTemperature }

// NativeTargetTemperature implements Climate.
func (e *Entity) NativeTargetTemperature() *float64 { return e.AttrNativeTargetTemperature }

// TargetTemperatureStep implements Climate.
func (e *Entity) TargetTemperatureStep() *float64 { return e.AttrTargetTemperatureStep }

// NativeTargetTemperatureHigh implements Climate.
func (e *Entity) NativeTargetTemperatureHigh() *float64 { return e.AttrNativeTargetTemperatureHigh }

// NativeTargetTemperatureLow implements Climate.
func (e *Entity) NativeTargetTemperatureLow() *float64 { return e.AttrNativeTargetTemperatureLow }

// PresetMode implements Climate.
func (e *Entity) PresetMode() *string { return e.AttrPresetMode }

// PresetModes implements Climate.
func (e *Entity) PresetModes() []string { return e.AttrPresetModes }

// FanMode implements Climate.
func (e *Entity) FanMode() *string { return e.AttrFanMode }

// FanModes implements Climate.
func (e *Entity) FanModes() []string { return e.AttrFanModes }

// SwingMode implements Climate.
func (e *Entity) SwingMode() *string { return e.AttrSwingMode }

// SwingModes implements Climate.
func (e *Entity) SwingModes() []string { return e.AttrSwingModes }

// SwingHorizontalMode implements Climate.
func (e *Entity) SwingHorizontalMode() *string { return e.AttrSwingHorizontalMode }

// SwingHorizontalModes implements Climate.
func (e *Entity) SwingHorizontalModes() []string { return e.AttrSwingHorizontalModes }

// defaultTemp is a default limit in the native unit, and whether it is
// still Python's int (not converted).
func (e *Entity) defaultTemp(c float64) (float64, bool) {
	native := e.self().NativeTemperatureUnit()
	if native == units.TemperatureCelsius {
		return c, true
	}
	v, err := units.Temperature.Convert(c, new(units.TemperatureCelsius), &native)
	if err != nil {
		return c, true
	}
	return v, false
}

// MinTemp implements Climate.
func (e *Entity) MinTemp() float64 {
	if v, ok := e.AttrMinTemp.Get(); ok {
		return v
	}
	v, _ := e.defaultTemp(DefaultMinTemp)
	return v
}

// MaxTemp implements Climate.
func (e *Entity) MaxTemp() float64 {
	if v, ok := e.AttrMaxTemp.Get(); ok {
		return v
	}
	v, _ := e.defaultTemp(DefaultMaxTemp)
	return v
}

// MinHumidity implements Climate.
func (e *Entity) MinHumidity() float64 {
	if v, ok := e.AttrMinHumidity.Get(); ok {
		return v
	}
	return DefaultMinHumidity
}

// MaxHumidity implements Climate.
func (e *Entity) MaxHumidity() float64 {
	if v, ok := e.AttrMaxHumidity.Get(); ok {
		return v
	}
	return DefaultMaxHumidity
}

// TargetHumidityStep implements Climate.
func (e *Entity) TargetHumidityStep() *int64 { return e.AttrTargetHumidityStep }

// SupportedFeatures is ClimateEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if f := e.Attr.SupportedFeatures; f != nil {
		return f
	}
	var zero int64
	return &zero
}

func features(c Climate) int64 {
	if f := c.SupportedFeatures(); f != nil {
		return *f
	}
	return 0
}

// number is a Python number: an int (an unconverted int default) or a
// float.
type number struct {
	v     float64
	isInt bool
}

func (n number) value() any {
	if n.isInt {
		return int64(n.v)
	}
	return n.v
}

// limits are min_temp, max_temp, min_humidity and max_humidity as Python
// numbers: the int defaults stay ints.
func (e *Entity) limits(u Climate) (minT, maxT, minH, maxH number) {
	minT, maxT = number{u.MinTemp(), false}, number{u.MaxTemp(), false}
	if !e.AttrMinTemp.IsSet() {
		_, minT.isInt = e.defaultTemp(DefaultMinTemp)
	}
	if !e.AttrMaxTemp.IsSet() {
		_, maxT.isInt = e.defaultTemp(DefaultMaxTemp)
	}
	minH = number{u.MinHumidity(), !e.AttrMinHumidity.IsSet()}
	maxH = number{u.MaxHumidity(), !e.AttrMaxHumidity.IsSet()}
	return
}

// displayTemp is helpers.temperature.display_temp: t in the system unit,
// rounded to the precision.
func displayTemp(sys string, t number, unit string, precision float64) any {
	if unit != sys {
		v, err := units.Temperature.Convert(t.v, &unit, &sys)
		if err == nil {
			t = number{v, false}
		}
	}
	switch precision {
	case PrecisionHalves:
		return math.RoundToEven(t.v*2) / 2.0
	case PrecisionTenths:
		if t.isInt {
			return t.value()
		}
		return pyval.Round(t.v, 1)
	}
	return int64(math.RoundToEven(t.v))
}

func (e *Entity) showTemp(u Climate, t *float64) any {
	if t == nil {
		return nil
	}
	return displayTemp(e.systemUnit(), number{*t, false}, u.NativeTemperatureUnit(), u.Precision())
}

func strList(items []string) *pyval.List {
	l := pyval.NewList()
	for _, s := range items {
		l.Items = append(l.Items, s)
	}
	return l
}

func optList(items []string) any {
	if items == nil {
		return nil
	}
	return strList(items)
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// CapabilityAttributes implements entity.Entity.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	u := e.self()
	sf := features(u)
	sys, native, prec := e.systemUnit(), u.NativeTemperatureUnit(), u.Precision()
	minT, maxT, minH, maxH := e.limits(u)
	d := pyval.DictOf(
		AttrHVACModes, strList(u.HVACModes()),
		AttrTemperatureUnit, sys,
		AttrMinTemp, displayTemp(sys, minT, native, prec),
		AttrMaxTemp, displayTemp(sys, maxT, native, prec),
	)
	if s := u.TargetTemperatureStep(); s != nil && *s != 0 {
		_ = d.Set(AttrTargetTempStep, *s)
	}
	if sf&FeatureTargetHumidity != 0 {
		_ = d.Set(AttrMinHumidity, minH.value())
		_ = d.Set(AttrMaxHumidity, maxH.value())
		if s := u.TargetHumidityStep(); s != nil {
			_ = d.Set(AttrTargetHumidityStep, *s)
		}
	}
	if sf&FeatureFanMode != 0 {
		_ = d.Set(AttrFanModes, optList(u.FanModes()))
	}
	if sf&FeaturePresetMode != 0 {
		_ = d.Set(AttrPresetModes, optList(u.PresetModes()))
	}
	if sf&FeatureSwingMode != 0 {
		_ = d.Set(AttrSwingModes, optList(u.SwingModes()))
	}
	if sf&FeatureSwingHorizontalMode != 0 {
		_ = d.Set(AttrSwingHorizontalModes, optList(u.SwingHorizontalModes()))
	}
	return d
}

// StateAttributes implements entity.Entity (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	u := e.self()
	sf := features(u)
	d := pyval.DictOf(AttrCurrentTemperature, e.showTemp(u, u.NativeCurrentTemperature()))
	if sf&FeatureTargetTemperature != 0 {
		_ = d.Set(AttrTemperature, e.showTemp(u, u.NativeTargetTemperature()))
	}
	if sf&FeatureTargetTemperatureRange != 0 {
		_ = d.Set(AttrTargetTempHigh, e.showTemp(u, u.NativeTargetTemperatureHigh()))
		_ = d.Set(AttrTargetTempLow, e.showTemp(u, u.NativeTargetTemperatureLow()))
	}
	if h := u.CurrentHumidity(); h != nil {
		_ = d.Set(AttrCurrentHumidity, h)
	}
	if sf&FeatureTargetHumidity != 0 {
		_ = d.Set(AttrHumidity, u.TargetHumidity())
	}
	if sf&FeatureFanMode != 0 {
		_ = d.Set(AttrFanMode, optStr(u.FanMode()))
	}
	if a := u.HVACAction(); a != nil && *a != "" {
		_ = d.Set(AttrHVACAction, *a)
	}
	if sf&FeaturePresetMode != 0 {
		_ = d.Set(AttrPresetMode, optStr(u.PresetMode()))
	}
	if sf&FeatureSwingMode != 0 {
		_ = d.Set(AttrSwingMode, optStr(u.SwingMode()))
	}
	if sf&FeatureSwingHorizontalMode != 0 {
		_ = d.Set(AttrSwingHorizontalMode, optStr(u.SwingHorizontalMode()))
	}
	return d
}

// State is the HVAC mode (final).
//
// shortcut: a mode that is not an HVACMode is shown as is; HA raises.
func (e *Entity) State() any {
	if m := e.self().HVACMode(); m != nil {
		return *m
	}
	return nil
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

// read reads properties under the entity's attribute lock.
func read[T any](c Climate, fn func() T) T {
	var v T
	c.EntityBase().Mutate(func() { v = fn() })
	return v
}

// validMode is _valid_mode_or_raise.
func validMode(kind, mode string, modes []string) error {
	if len(modes) > 0 && slices.Contains(modes, mode) {
		return nil
	}
	return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "not_valid_" + kind + "_mode",
		Placeholders: map[string]string{"mode": mode, "modes": strings.Join(modes, ", ")},
		Order:        []string{"mode", "modes"}}
}

// SetHVACMode calls the entity's async_set_hvac_mode.
func SetHVACMode(ctx context.Context, c Climate, mode string) error {
	if s, ok := c.(HVACModeSetter); ok {
		return s.SetHVACMode(ctx, mode)
	}
	return entity.ErrNotImplemented
}

// DefaultTurnOn is ClimateEntity.async_turn_on without a turn_on: the
// other mode of an off/X pair, else heat_cool, heat or cool.
func DefaultTurnOn(ctx context.Context, c Climate) error {
	modes := read(c, c.HVACModes)
	if len(modes) == 2 && slices.Contains(modes, HVACOff) {
		for _, m := range modes {
			if m != HVACOff {
				return SetHVACMode(ctx, c, m)
			}
		}
	}
	for _, m := range []string{HVACHeatCool, HVACHeat, HVACCool} {
		if slices.Contains(modes, m) {
			return SetHVACMode(ctx, c, m)
		}
	}
	return entity.ErrNotImplemented
}

// DefaultTurnOff is ClimateEntity.async_turn_off without a turn_off: the
// off mode.
func DefaultTurnOff(ctx context.Context, c Climate) error {
	if slices.Contains(read(c, c.HVACModes), HVACOff) {
		return SetHVACMode(ctx, c, HVACOff)
	}
	return entity.ErrNotImplemented
}

// TurnOn is async_turn_on.
func TurnOn(ctx context.Context, c Climate) error {
	if t, ok := c.(TurnOner); ok {
		return t.TurnOn(ctx)
	}
	return DefaultTurnOn(ctx, c)
}

// TurnOff is async_turn_off.
func TurnOff(ctx context.Context, c Climate) error {
	if t, ok := c.(TurnOffer); ok {
		return t.TurnOff(ctx)
	}
	return DefaultTurnOff(ctx, c)
}

// Toggle is async_toggle: on from off, else off.
func Toggle(ctx context.Context, c Climate) error {
	if t, ok := c.(Toggler); ok {
		return t.Toggle(ctx)
	}
	if m := read(c, c.HVACMode); m != nil && *m == HVACOff {
		return TurnOn(ctx, c)
	}
	return TurnOff(ctx, c)
}
