package weather

import (
	"context"
	"math"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
)

// Properties are the optional overrides a weather entity can implement.
type Properties interface {
	Condition() *string
	NativeTemperature() *float64
	NativeTemperatureUnit() string
	NativeApparentTemperature() *float64
	NativeDewPoint() *float64
	Humidity() *float64
	NativePressure() *float64
	NativePressureUnit() string
	NativeWindSpeed() *float64
	NativeWindSpeedUnit() string
	NativeWindGustSpeed() *float64
	WindBearing() any
	NativeVisibility() *float64
	NativeVisibilityUnit() string
	NativePrecipitationUnit() string
	Ozone() *float64
	CloudCoverage() *float64
	UVIndex() *float64
	ForecastDaily(ctx context.Context) ([]Forecast, error)
	ForecastHourly(ctx context.Context) ([]Forecast, error)
	ForecastTwiceDaily(ctx context.Context) ([]Forecast, error)
}

// Fields holds default attribute values on Entity (maps to HA's _attr_*).
type Fields struct {
	Condition               *string
	NativeTemperature       *float64
	NativeTemperatureUnit   string
	NativeApparentTemp      *float64
	NativeDewPoint          *float64
	Humidity                *float64
	NativePressure          *float64
	NativePressureUnit      string
	NativeWindSpeed         *float64
	NativeWindSpeedUnit     string
	NativeWindGustSpeed     *float64
	WindBearing             any
	NativeVisibility        *float64
	NativeVisibilityUnit    string
	NativePrecipitationUnit string
	Ozone                   *float64
	CloudCoverage           *float64
	UVIndex                 *float64
	Precision               *float64
}

// ForecastListener receives converted forecasts (as a *pyval.List of *pyval.Dict, or nil).
type ForecastListener func(forecast *pyval.List)

type forecastSub struct {
	id int
	fn ForecastListener
}

// Entity is the base weather entity (homeassistant.components.weather.WeatherEntity).
type Entity struct {
	entity.Base
	Fields

	subMu  sync.Mutex
	nextID int
	subs   map[string][]forecastSub
}

var _ Properties = (*Entity)(nil)

func (e *Entity) self() Properties {
	if p, ok := e.Self().(Properties); ok {
		return p
	}
	return e
}

// Condition returns the weather condition.
func (e *Entity) Condition() *string { return e.Fields.Condition }

// NativeTemperature returns the temperature in native units.
func (e *Entity) NativeTemperature() *float64 { return e.Fields.NativeTemperature }

// NativeTemperatureUnit returns the unit for NativeTemperature.
func (e *Entity) NativeTemperatureUnit() string { return e.Fields.NativeTemperatureUnit }

// NativeApparentTemperature returns the apparent temperature in native units.
func (e *Entity) NativeApparentTemperature() *float64 { return e.Fields.NativeApparentTemp }

// NativeDewPoint returns the dew point in native units.
func (e *Entity) NativeDewPoint() *float64 { return e.Fields.NativeDewPoint }

// Humidity returns the relative humidity percentage.
func (e *Entity) Humidity() *float64 { return e.Fields.Humidity }

// NativePressure returns the atmospheric pressure in native units.
func (e *Entity) NativePressure() *float64 { return e.Fields.NativePressure }

// NativePressureUnit returns the unit for NativePressure.
func (e *Entity) NativePressureUnit() string { return e.Fields.NativePressureUnit }

// NativeWindSpeed returns the wind speed in native units.
func (e *Entity) NativeWindSpeed() *float64 { return e.Fields.NativeWindSpeed }

// NativeWindSpeedUnit returns the unit for NativeWindSpeed.
func (e *Entity) NativeWindSpeedUnit() string { return e.Fields.NativeWindSpeedUnit }

// NativeWindGustSpeed returns the wind gust speed in native units.
func (e *Entity) NativeWindGustSpeed() *float64 { return e.Fields.NativeWindGustSpeed }

// WindBearing returns the wind bearing (degrees or compass direction).
func (e *Entity) WindBearing() any { return e.Fields.WindBearing }

// NativeVisibility returns the visibility in native units.
func (e *Entity) NativeVisibility() *float64 { return e.Fields.NativeVisibility }

// NativeVisibilityUnit returns the unit for NativeVisibility.
func (e *Entity) NativeVisibilityUnit() string { return e.Fields.NativeVisibilityUnit }

// NativePrecipitationUnit returns the unit for forecast precipitation.
func (e *Entity) NativePrecipitationUnit() string { return e.Fields.NativePrecipitationUnit }

// Ozone returns the ozone level.
func (e *Entity) Ozone() *float64 { return e.Fields.Ozone }

// CloudCoverage returns the cloud coverage percentage.
func (e *Entity) CloudCoverage() *float64 { return e.Fields.CloudCoverage }

// UVIndex returns the UV index.
func (e *Entity) UVIndex() *float64 { return e.Fields.UVIndex }

// ForecastDaily returns the daily forecast in native units.
func (e *Entity) ForecastDaily(context.Context) ([]Forecast, error) { return nil, nil }

// ForecastHourly returns the hourly forecast in native units.
func (e *Entity) ForecastHourly(context.Context) ([]Forecast, error) { return nil, nil }

// ForecastTwiceDaily returns the twice-daily forecast in native units.
func (e *Entity) ForecastTwiceDaily(context.Context) ([]Forecast, error) { return nil, nil }

func (e *Entity) unitSystem() *units.System {
	if h := e.Hass(); h != nil {
		return units.For(h)
	}
	return units.Metric
}

func (e *Entity) registryOptionUnit(attr string) string {
	reg := e.RegistryEntry()
	if reg == nil || reg.Options == nil {
		return ""
	}
	raw, ok := reg.Options.GetStr(Domain)
	if !ok {
		return ""
	}
	wopts, ok := raw.(*pyval.Dict)
	if !ok {
		return ""
	}
	val, _ := wopts.GetStr(attr)
	v, _ := val.(string)
	if v != "" && slices.Contains(ValidUnits[attr], v) {
		return v
	}
	return ""
}

func (e *Entity) targetTempUnit() string {
	if u := e.registryOptionUnit(AttrTemperatureUnit); u != "" {
		return u
	}
	return e.unitSystem().Temperature
}

func (e *Entity) targetPressureUnit() string {
	if u := e.registryOptionUnit(AttrPressureUnit); u != "" {
		return u
	}
	if e.unitSystem().Name == units.SystemUSCustomary {
		return units.PressureInhg
	}
	return units.PressureHpa
}

func (e *Entity) targetWindSpeedUnit() string {
	if u := e.registryOptionUnit(AttrWindSpeedUnit); u != "" {
		return u
	}
	return e.unitSystem().WindSpeed
}

func (e *Entity) targetVisibilityUnit() string {
	if u := e.registryOptionUnit(AttrVisibilityUnit); u != "" {
		return u
	}
	return e.unitSystem().Length
}

func (e *Entity) targetPrecipitationUnit() string {
	if u := e.registryOptionUnit(AttrPrecipitationUnit); u != "" {
		return u
	}
	return e.unitSystem().AccumulatedPrecipitation
}

func convertVal(v float64, from, to string, conv *units.Converter, precision int) float64 {
	if from == "" || to == "" || from == to {
		return roundTo(v, precision)
	}
	out, err := conv.Convert(v, &from, &to)
	if err != nil {
		return roundTo(v, precision)
	}
	return roundTo(out, precision)
}

func roundTo(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	p := math.Pow(10, float64(digits))
	return math.Round(v*p) / p
}

// precision returns the temperature rounding precision after unit conversion
// (WeatherEntity.precision): 0.1 for Celsius, 1.0 (whole) otherwise, unless
// Fields.Precision is set.
func (e *Entity) precision(tempUnit string) float64 {
	if e.Fields.Precision != nil {
		return *e.Fields.Precision
	}
	if tempUnit == units.TemperatureCelsius {
		return 0.1
	}
	return 1.0
}

func convertTemp(v float64, fromUnit, toUnit string, prec float64) float64 {
	if fromUnit != "" && toUnit != "" && fromUnit != toUnit {
		if converted, err := units.Temperature.Convert(v, &fromUnit, &toUnit); err == nil {
			v = converted
		}
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	switch prec {
	case 0.5:
		return math.Round(v*2) / 2
	case 0.1:
		return math.Round(v*10) / 10
	default:
		return math.Round(v)
	}
}

// State returns the weather condition string (or nil -> unknown).
func (e *Entity) State() any {
	c := e.self().Condition()
	if c == nil {
		return nil
	}
	return *c
}

// CapabilityAttributes returns the display unit attributes.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	d := pyval.NewDict()
	_ = d.Set(AttrTemperatureUnit, e.targetTempUnit())
	_ = d.Set(AttrPressureUnit, e.targetPressureUnit())
	_ = d.Set(AttrWindSpeedUnit, e.targetWindSpeedUnit())
	_ = d.Set(AttrVisibilityUnit, e.targetVisibilityUnit())
	_ = d.Set(AttrPrecipitationUnit, e.targetPrecipitationUnit())
	return d
}

// StateAttributes returns the weather state attributes in display units.
func (e *Entity) StateAttributes() *pyval.Dict {
	p := e.self()
	d := pyval.NewDict()

	tempUnit := e.targetTempUnit()
	pressureUnit := e.targetPressureUnit()
	windUnit := e.targetWindSpeedUnit()
	visUnit := e.targetVisibilityUnit()
	prec := e.precision(tempUnit)

	natTemp := p.NativeTemperatureUnit()
	if natTemp == "" {
		natTemp = tempUnit
	}
	natPress := p.NativePressureUnit()
	if natPress == "" {
		natPress = pressureUnit
	}
	natWind := p.NativeWindSpeedUnit()
	if natWind == "" {
		natWind = windUnit
	}
	natVis := p.NativeVisibilityUnit()
	if natVis == "" {
		natVis = visUnit
	}

	if v := p.NativeTemperature(); v != nil {
		_ = d.Set(AttrTemperature, convertTemp(*v, natTemp, tempUnit, prec))
	}
	if v := p.NativeApparentTemperature(); v != nil {
		_ = d.Set(AttrApparentTemperature, convertTemp(*v, natTemp, tempUnit, prec))
	}
	if v := p.NativeDewPoint(); v != nil {
		_ = d.Set(AttrDewPoint, convertTemp(*v, natTemp, tempUnit, prec))
	}
	if v := p.Humidity(); v != nil {
		_ = d.Set(AttrHumidity, roundTo(*v, 0))
	}
	if v := p.Ozone(); v != nil {
		_ = d.Set(AttrOzone, *v)
	}
	if v := p.CloudCoverage(); v != nil {
		_ = d.Set(AttrCloudCoverage, *v)
	}
	if v := p.UVIndex(); v != nil {
		_ = d.Set(AttrUVIndex, *v)
	}
	if v := p.NativePressure(); v != nil {
		_ = d.Set(AttrPressure, convertVal(*v, natPress, pressureUnit, units.Pressure, 2))
	}
	if v := p.WindBearing(); v != nil {
		_ = d.Set(AttrWindBearing, v)
	}
	if v := p.NativeWindGustSpeed(); v != nil {
		_ = d.Set(AttrWindGustSpeed, convertVal(*v, natWind, windUnit, units.Speed, 2))
	}
	if v := p.NativeWindSpeed(); v != nil {
		_ = d.Set(AttrWindSpeed, convertVal(*v, natWind, windUnit, units.Speed, 2))
	}
	if v := p.NativeVisibility(); v != nil {
		_ = d.Set(AttrVisibility, convertVal(*v, natVis, visUnit, units.Distance, 2))
	}

	return d
}

// ConvertForecast converts native Forecast entries to a *pyval.List of *pyval.Dict
// in the entity's display units.
func (e *Entity) ConvertForecast(forecasts []Forecast) *pyval.List {
	p := e.self()
	tempUnit := e.targetTempUnit()
	pressureUnit := e.targetPressureUnit()
	windUnit := e.targetWindSpeedUnit()
	precipUnit := e.targetPrecipitationUnit()
	prec := e.precision(tempUnit)

	natTemp := p.NativeTemperatureUnit()
	if natTemp == "" {
		natTemp = tempUnit
	}
	natPress := p.NativePressureUnit()
	if natPress == "" {
		natPress = pressureUnit
	}
	natWind := p.NativeWindSpeedUnit()
	if natWind == "" {
		natWind = windUnit
	}
	natPrecip := p.NativePrecipitationUnit()
	if natPrecip == "" {
		natPrecip = precipUnit
	}

	items := make([]any, 0, len(forecasts))
	for _, f := range forecasts {
		d := pyval.NewDict()
		_ = d.Set(AttrForecastTime, f.Datetime)
		if f.IsDaytime != nil {
			_ = d.Set(AttrForecastIsDaytime, *f.IsDaytime)
		}
		if f.Condition != nil {
			_ = d.Set(AttrForecastCondition, *f.Condition)
		}
		if f.NativeTemp != nil {
			_ = d.Set(AttrForecastTemp, convertTemp(*f.NativeTemp, natTemp, tempUnit, prec))
		} else {
			_ = d.Set(AttrForecastTemp, nil)
		}
		if f.NativeTempLow != nil {
			_ = d.Set(AttrForecastTempLow, convertTemp(*f.NativeTempLow, natTemp, tempUnit, prec))
		}
		if f.NativeApparentTemp != nil {
			_ = d.Set(AttrForecastApparentTemp, convertTemp(*f.NativeApparentTemp, natTemp, tempUnit, prec))
		}
		if f.NativeDewPoint != nil {
			_ = d.Set(AttrForecastDewPoint, convertTemp(*f.NativeDewPoint, natTemp, tempUnit, prec))
		}
		if f.Humidity != nil {
			_ = d.Set(AttrForecastHumidity, roundTo(*f.Humidity, 0))
		}
		if f.NativePrecipitation != nil {
			_ = d.Set(AttrForecastPrecipitation, convertVal(*f.NativePrecipitation, natPrecip, precipUnit, units.Distance, 2))
		}
		if f.PrecipitationProbability != nil {
			_ = d.Set(AttrForecastPrecipitationProbability, *f.PrecipitationProbability)
		}
		if f.NativePressure != nil {
			_ = d.Set(AttrForecastPressure, convertVal(*f.NativePressure, natPress, pressureUnit, units.Pressure, 2))
		}
		if f.WindBearing != nil {
			_ = d.Set(AttrForecastWindBearing, f.WindBearing)
		}
		if f.NativeWindSpeed != nil {
			_ = d.Set(AttrForecastWindSpeed, convertVal(*f.NativeWindSpeed, natWind, windUnit, units.Speed, 2))
		}
		if f.NativeWindGustSpeed != nil {
			_ = d.Set(AttrForecastWindGustSpeed, convertVal(*f.NativeWindGustSpeed, natWind, windUnit, units.Speed, 2))
		}
		if f.CloudCoverage != nil {
			_ = d.Set(AttrForecastCloudCoverage, *f.CloudCoverage)
		}
		if f.UVIndex != nil {
			_ = d.Set(AttrForecastUVIndex, *f.UVIndex)
		}
		items = append(items, d)
	}
	return pyval.NewList(items...)
}

// FetchForecast calls the matching Forecast* method on the entity and converts it.
func (e *Entity) FetchForecast(ctx context.Context, forecastType string) (*pyval.List, error) {
	p := e.self()
	var (
		native []Forecast
		err    error
	)
	switch forecastType {
	case ForecastDaily:
		native, err = p.ForecastDaily(ctx)
	case ForecastHourly:
		native, err = p.ForecastHourly(ctx)
	case ForecastTwiceDaily:
		native, err = p.ForecastTwiceDaily(ctx)
	default:
		return pyval.NewList(), nil
	}
	if err != nil {
		return nil, err
	}
	if native == nil {
		return pyval.NewList(), nil
	}
	return e.ConvertForecast(native), nil
}

// SubscribeForecast registers a listener for forecast updates of forecastType.
func (e *Entity) SubscribeForecast(forecastType string, fn ForecastListener) func() {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	if e.subs == nil {
		e.subs = make(map[string][]forecastSub)
	}
	e.nextID++
	id := e.nextID
	e.subs[forecastType] = append(e.subs[forecastType], forecastSub{id: id, fn: fn})
	return func() {
		e.subMu.Lock()
		defer e.subMu.Unlock()
		list := e.subs[forecastType]
		for i, s := range list {
			if s.id == id {
				e.subs[forecastType] = append(list[:i], list[i+1:]...)
				break
			}
		}
	}
}

// NotifyForecastListeners pushes updated forecasts for the given forecast types
// to all active subscribers.
func (e *Entity) NotifyForecastListeners(ctx context.Context, forecastTypes ...string) {
	for _, ft := range forecastTypes {
		e.subMu.Lock()
		list := slices.Clone(e.subs[ft])
		e.subMu.Unlock()
		if len(list) == 0 {
			continue
		}
		fc, err := e.FetchForecast(ctx, ft)
		if err != nil {
			continue
		}
		for _, s := range list {
			s.fn(fc)
		}
	}
}
