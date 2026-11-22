// Package waterheater is the water_heater domain
// (homeassistant/components/water_heater): water heater entities with
// current/target temperature shown in the configured unit system, operation
// modes, away mode, and their services.
//
// shortcut: no conditions, triggers, device_action, reproduce_state or
// significant_change; the deprecated non-native temperature properties
// are not migrated.
package waterheater

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// Domain is the water_heater domain.
const Domain = "water_heater"

// ScanInterval is the polling interval of water_heater platforms.
const ScanInterval = 60 * time.Second

// Default temperature limits (°F).
const (
	DefaultMinTemp = 110
	DefaultMaxTemp = 140
)

// Precisions (PRECISION_*).
const (
	PrecisionWhole  = 1.0
	PrecisionHalves = 0.5
	PrecisionTenths = 0.1
)

// Operation modes (STATE_*).
const (
	StateEco         = "eco"
	StateElectric    = "electric"
	StatePerformance = "performance"
	StateHighDemand  = "high_demand"
	StateHeatPump    = "heat_pump"
	StateGas         = "gas"
)

// Features (WaterHeaterEntityFeature).
const (
	FeatureTargetTemperature int64 = 1
	FeatureOperationMode     int64 = 2
	FeatureAwayMode          int64 = 4
	FeatureOnOff             int64 = 8
)

// Capability attributes (WaterHeaterCapabilityAttribute).
const (
	AttrMinTemp         = "min_temp"
	AttrMaxTemp         = "max_temp"
	AttrTargetTempStep  = "target_temp_step"
	AttrOperationList   = "operation_list"
	AttrTemperatureUnit = "temperature_unit"
)

// State attributes (WaterHeaterStateAttribute) and service arguments.
const (
	AttrCurrentTemperature = "current_temperature"
	AttrTargetTemperature  = "temperature"
	AttrTargetTempHigh     = "target_temp_high"
	AttrTargetTempLow      = "target_temp_low"
	AttrOperationMode      = "operation_mode"
	AttrAwayMode           = "away_mode"
)

// Services (WaterHeaterService).
const (
	ServiceSetAwayMode      = "set_away_mode"
	ServiceSetOperationMode = "set_operation_mode"
	ServiceSetTemperature   = "set_temperature"
)

var unrecorded = []string{AttrOperationList, AttrMinTemp, AttrMaxTemp, AttrTargetTempStep}

// WaterHeater is a water heater entity: Entity's properties, which an
// integration overrides by defining the method on its own type.
type WaterHeater interface {
	entity.Entity
	// WaterHeaterEntity returns the embedded Entity.
	WaterHeaterEntity() *Entity
	NativeTemperatureUnit() string
	Precision() float64
	CurrentOperation() *string
	OperationList() []string
	NativeCurrentTemperature() *float64
	NativeTargetTemperature() *float64
	NativeTargetTemperatureHigh() *float64
	NativeTargetTemperatureLow() *float64
	TargetTemperatureStep() *float64
	IsAwayModeOn() *bool
	MinTemp() float64
	MaxTemp() float64
}

// Action interfaces implemented by water heater integrations.
type (
	// TemperatureSetter is async_set_temperature. kwargs holds the service
	// data with temperature converted to the native unit.
	TemperatureSetter interface {
		SetTemperature(ctx context.Context, kwargs *pyval.Dict) error
	}
	// OperationModeSetter is async_set_operation_mode.
	OperationModeSetter interface {
		SetOperationMode(ctx context.Context, mode string) error
	}
	// TurnOner is async_turn_on.
	TurnOner interface {
		TurnOn(ctx context.Context) error
	}
	// TurnOffer is async_turn_off.
	TurnOffer interface {
		TurnOff(ctx context.Context) error
	}
	// AwayModeOner is async_turn_away_mode_on.
	AwayModeOner interface {
		TurnAwayModeOn(ctx context.Context) error
	}
	// AwayModeOffer is async_turn_away_mode_off.
	AwayModeOffer interface {
		TurnAwayModeOff(ctx context.Context) error
	}
)

// Entity is the base of water heater entities (WaterHeaterEntity). Embed
// it, set the Attr fields (or override the WaterHeater methods), and
// implement the action interfaces of the supported features.
type Entity struct {
	entity.Base
	// AttrNativeTemperatureUnit is required; empty is the system unit.
	AttrNativeTemperatureUnit string
	// AttrPrecision unset is tenths with °C as the system unit, else whole.
	AttrPrecision entity.Opt[float64]

	AttrCurrentOperation            *string
	AttrOperationList               []string
	AttrNativeCurrentTemperature    *float64
	AttrNativeTargetTemperature     *float64
	AttrNativeTargetTemperatureHigh *float64
	AttrNativeTargetTemperatureLow  *float64
	AttrTargetTemperatureStep       *float64
	AttrIsAwayModeOn                *bool

	// AttrMinTemp and AttrMaxTemp unset are the defaults converted from °F.
	AttrMinTemp entity.Opt[float64]
	AttrMaxTemp entity.Opt[float64]
}

var _ WaterHeater = (*Entity)(nil)

// WaterHeaterEntity implements WaterHeater.
func (e *Entity) WaterHeaterEntity() *Entity { return e }

func (e *Entity) self() WaterHeater {
	if v, ok := e.Self().(WaterHeater); ok && v.WaterHeaterEntity() == e {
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

// NativeTemperatureUnit implements WaterHeater.
//
// shortcut: HA raises AttributeError when the unit is not set.
func (e *Entity) NativeTemperatureUnit() string {
	if e.AttrNativeTemperatureUnit == "" {
		return e.systemUnit()
	}
	return e.AttrNativeTemperatureUnit
}

// Precision implements WaterHeater.
func (e *Entity) Precision() float64 {
	if v, ok := e.AttrPrecision.Get(); ok {
		return v
	}
	if e.systemUnit() == units.TemperatureCelsius {
		return PrecisionTenths
	}
	return PrecisionWhole
}

// CurrentOperation implements WaterHeater.
func (e *Entity) CurrentOperation() *string { return e.AttrCurrentOperation }

// OperationList implements WaterHeater.
func (e *Entity) OperationList() []string { return e.AttrOperationList }

// NativeCurrentTemperature implements WaterHeater.
func (e *Entity) NativeCurrentTemperature() *float64 { return e.AttrNativeCurrentTemperature }

// NativeTargetTemperature implements WaterHeater.
func (e *Entity) NativeTargetTemperature() *float64 { return e.AttrNativeTargetTemperature }

// NativeTargetTemperatureHigh implements WaterHeater.
func (e *Entity) NativeTargetTemperatureHigh() *float64 { return e.AttrNativeTargetTemperatureHigh }

// NativeTargetTemperatureLow implements WaterHeater.
func (e *Entity) NativeTargetTemperatureLow() *float64 { return e.AttrNativeTargetTemperatureLow }

// TargetTemperatureStep implements WaterHeater.
func (e *Entity) TargetTemperatureStep() *float64 { return e.AttrTargetTemperatureStep }

// IsAwayModeOn implements WaterHeater.
func (e *Entity) IsAwayModeOn() *bool { return e.AttrIsAwayModeOn }

// defaultTemp converts a Fahrenheit default limit into the native unit,
// reporting whether the value stays a Python int (unconverted).
func (e *Entity) defaultTemp(f float64) (float64, bool) {
	native := e.self().NativeTemperatureUnit()
	if native == units.TemperatureFahrenheit {
		return f, true
	}
	v, err := units.Temperature.Convert(f, new(units.TemperatureFahrenheit), &native)
	if err != nil {
		return f, true
	}
	return v, false
}

// MinTemp implements WaterHeater.
func (e *Entity) MinTemp() float64 {
	if v, ok := e.AttrMinTemp.Get(); ok {
		return v
	}
	v, _ := e.defaultTemp(DefaultMinTemp)
	return v
}

// MaxTemp implements WaterHeater.
func (e *Entity) MaxTemp() float64 {
	if v, ok := e.AttrMaxTemp.Get(); ok {
		return v
	}
	v, _ := e.defaultTemp(DefaultMaxTemp)
	return v
}

// SupportedFeatures is WaterHeaterEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if f := e.Attr.SupportedFeatures; f != nil {
		return f
	}
	var zero int64
	return &zero
}

func features(w WaterHeater) int64 {
	if f := w.SupportedFeatures(); f != nil {
		return *f
	}
	return 0
}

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

func (e *Entity) limits(w WaterHeater) (minT, maxT number) {
	minT, maxT = number{w.MinTemp(), false}, number{w.MaxTemp(), false}
	if !e.AttrMinTemp.IsSet() {
		_, minT.isInt = e.defaultTemp(DefaultMinTemp)
	}
	if !e.AttrMaxTemp.IsSet() {
		_, maxT.isInt = e.defaultTemp(DefaultMaxTemp)
	}
	return
}

// displayTemp is helpers.temperature.display_temp.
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

func (e *Entity) showTemp(w WaterHeater, t *float64) any {
	if t == nil {
		return nil
	}
	return displayTemp(e.systemUnit(), number{*t, false}, w.NativeTemperatureUnit(), w.Precision())
}

func optList(items []string) any {
	if items == nil {
		return nil
	}
	l := pyval.NewList()
	for _, s := range items {
		l.Items = append(l.Items, s)
	}
	return l
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// CapabilityAttributes implements entity.Entity.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	w := e.self()
	sf := features(w)
	sys, native, prec := e.systemUnit(), w.NativeTemperatureUnit(), w.Precision()
	minT, maxT := e.limits(w)
	d := pyval.DictOf(
		AttrMinTemp, displayTemp(sys, minT, native, prec),
		AttrMaxTemp, displayTemp(sys, maxT, native, prec),
		AttrTemperatureUnit, sys,
	)
	if s := w.TargetTemperatureStep(); s != nil && *s != 0 {
		_ = d.Set(AttrTargetTempStep, *s)
	}
	if sf&FeatureOperationMode != 0 {
		_ = d.Set(AttrOperationList, optList(w.OperationList()))
	}
	return d
}

// StateAttributes implements entity.Entity (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	w := e.self()
	d := pyval.DictOf(
		AttrCurrentTemperature, e.showTemp(w, w.NativeCurrentTemperature()),
		AttrTargetTemperature, e.showTemp(w, w.NativeTargetTemperature()),
		AttrTargetTempHigh, e.showTemp(w, w.NativeTargetTemperatureHigh()),
		AttrTargetTempLow, e.showTemp(w, w.NativeTargetTemperatureLow()),
	)
	sf := features(w)
	if sf&FeatureOperationMode != 0 {
		_ = d.Set(AttrOperationMode, optStr(w.CurrentOperation()))
	}
	if sf&FeatureAwayMode != 0 {
		away := entity.StateOff
		if b := w.IsAwayModeOn(); b != nil && *b {
			away = entity.StateOn
		}
		_ = d.Set(AttrAwayMode, away)
	}
	return d
}

// State returns CurrentOperation (final).
func (e *Entity) State() any {
	if m := e.self().CurrentOperation(); m != nil {
		return *m
	}
	return nil
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

func read[T any](w WaterHeater, fn func() T) T {
	var v T
	w.EntityBase().Mutate(func() { v = fn() })
	return v
}

func handleSetOperationMode(ctx context.Context, w WaterHeater, mode string) error {
	opList := read(w, w.OperationList)
	entityID := w.EntityBase().EntityID()
	if opList == nil {
		return &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "operation_list_not_defined",
			Placeholders: map[string]string{
				"entity_id":      entityID,
				"operation_mode": mode,
			},
			Order: []string{"entity_id", "operation_mode"},
		}
	}
	if !slices.Contains(opList, mode) {
		return &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "not_valid_operation_mode",
			Placeholders: map[string]string{
				"entity_id":      entityID,
				"operation_mode": mode,
				"operation_list": strings.Join(opList, ", "),
			},
			Order: []string{"entity_id", "operation_mode", "operation_list"},
		}
	}
	if s, ok := w.(OperationModeSetter); ok {
		return s.SetOperationMode(ctx, mode)
	}
	return entity.ErrNotImplemented
}

func setTemperature(ctx context.Context, w WaterHeater, data *pyval.Dict) error {
	native := read(w, w.NativeTemperatureUnit)
	sys := w.WaterHeaterEntity().systemUnit()
	kwargs := pyval.NewDict()
	for i := range data.Len() {
		k, v := data.At(i)
		if k == AttrTargetTemperature {
			temp := v.(float64)
			if sys != native {
				converted, err := units.Temperature.Convert(temp, &sys, &native)
				if err != nil {
					return err
				}
				temp = converted
			}
			_ = kwargs.Set(k, temp)
			continue
		}
		_ = kwargs.Set(k, v)
	}
	if s, ok := w.(TemperatureSetter); ok {
		return s.SetTemperature(ctx, kwargs)
	}
	return entity.ErrNotImplemented
}

// Setup creates the water_heater component and registers its services.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	f, opt, req := schema.F, schema.Optional, schema.Required
	asWH := func(fn func(ctx context.Context, w WaterHeater, data *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			wh, ok := e.(WaterHeater)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			data := call.Data
			if data == nil {
				data = pyval.NewDict()
			}
			return nil, fn(ctx, wh, data)
		}
	}
	reg := func(name string, s entity.Service, fn func(ctx context.Context, w WaterHeater, data *pyval.Dict) error) {
		s.Func = asWH(fn)
		c.RegisterEntityService(name, s)
	}

	reg(entity.ServiceTurnOn, entity.Service{RequiredFeatures: []int64{FeatureOnOff}},
		func(ctx context.Context, w WaterHeater, _ *pyval.Dict) error {
			if t, ok := w.(TurnOner); ok {
				return t.TurnOn(ctx)
			}
			return entity.ErrNotImplemented
		})
	reg(entity.ServiceTurnOff, entity.Service{RequiredFeatures: []int64{FeatureOnOff}},
		func(ctx context.Context, w WaterHeater, _ *pyval.Dict) error {
			if t, ok := w.(TurnOffer); ok {
				return t.TurnOff(ctx)
			}
			return entity.ErrNotImplemented
		})
	reg(ServiceSetAwayMode, entity.Service{
		RequiredFeatures: []int64{FeatureAwayMode},
		RawData:          true,
		Fields:           []schema.Field{f(req(AttrAwayMode), schema.Boolean)},
	}, func(ctx context.Context, w WaterHeater, d *pyval.Dict) error {
		v, _ := d.GetStr(AttrAwayMode)
		if v.(bool) {
			if t, ok := w.(AwayModeOner); ok {
				return t.TurnAwayModeOn(ctx)
			}
			return entity.ErrNotImplemented
		}
		if t, ok := w.(AwayModeOffer); ok {
			return t.TurnAwayModeOff(ctx)
		}
		return entity.ErrNotImplemented
	})
	reg(ServiceSetTemperature, entity.Service{
		RequiredFeatures: []int64{FeatureTargetTemperature},
		RawData:          true,
		Fields: []schema.Field{
			f(req(AttrTargetTemperature), schema.CoerceFloat),
			f(opt(AttrOperationMode), schema.String),
		},
	}, setTemperature)
	reg(ServiceSetOperationMode, entity.Service{
		RequiredFeatures: []int64{FeatureOperationMode},
		Fields:           []schema.Field{f(req(AttrOperationMode), schema.String)},
	}, func(ctx context.Context, w WaterHeater, d *pyval.Dict) error {
		v, _ := d.GetStr(AttrOperationMode)
		return handleSetOperationMode(ctx, w, pyval.Str(v))
	})
	return c
}
