package units

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
)

// System is a unit system (UnitSystem).
type System struct {
	Name                     string
	AccumulatedPrecipitation string
	Area                     string
	Length                   string
	Mass                     string
	Pressure                 string
	Temperature              string
	Volume                   string
	WindSpeed                string
	conversions              map[[2]string]string
}

// Unit system keys.
const (
	SystemMetric       = "metric"
	SystemUSCustomary  = "us_customary"
	systemImperialName = "imperial"
)

var massUnits = []string{MassPounds, MassOunces, MassKilograms, MassGrams}

func isValidUnit(unit, unitType string) bool {
	var c *Converter
	switch unitType {
	case TypeLength, TypeAccumulatedPrecipitation:
		c = Distance
	case TypeWindSpeed:
		c = Speed
	case TypeTemperature:
		return unit == TemperatureFahrenheit || unit == TemperatureCelsius
	case TypeMass:
		return slices.Contains(massUnits, unit)
	case TypeVolume:
		c = Volume
	case TypePressure:
		c = Pressure
	case TypeArea:
		c = Area
	default:
		return false
	}
	return c.IsValid(&unit)
}

// NewSystem validates the units and returns a unit system (UnitSystem()).
// conversions maps (device class, unit) to the converted unit.
func NewSystem(name string, s System, conversions map[[2]string]string) (*System, error) {
	var errs []string
	for _, p := range [][2]string{
		{s.AccumulatedPrecipitation, TypeAccumulatedPrecipitation},
		{s.Area, TypeArea},
		{s.Temperature, TypeTemperature},
		{s.Length, TypeLength},
		{s.WindSpeed, TypeWindSpeed},
		{s.Volume, TypeVolume},
		{s.Mass, TypeMass},
		{s.Pressure, TypePressure},
	} {
		if !isValidUnit(p[0], p[1]) {
			errs = append(errs, fmt.Sprintf("%s is not a recognized %s unit.", p[0], p[1]))
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, ", ")}
	}
	s.Name = name
	s.conversions = conversions
	return &s, nil
}

// ConvertedUnit returns the unit a device class and original unit are
// converted to, or nil (get_converted_unit).
func (s *System) ConvertedUnit(deviceClass, originalUnit *string) *string {
	if v, ok := s.conversions[[2]string{key(deviceClass), key(originalUnit)}]; ok {
		return &v
	}
	return nil
}

// AsDict is as_dict.
func (s *System) AsDict() [][2]string {
	return [][2]string{
		{TypeLength, s.Length},
		{TypeAccumulatedPrecipitation, s.AccumulatedPrecipitation},
		{TypeArea, s.Area},
		{TypeMass, s.Mass},
		{TypePressure, s.Pressure},
		{TypeTemperature, s.Temperature},
		{TypeVolume, s.Volume},
		{TypeWindSpeed, s.WindSpeed},
	}
}

// ConvertTemperature converts a temperature to the system's unit.
func (s *System) ConvertTemperature(v float64, from string) (float64, error) {
	return Temperature.Convert(v, &from, &s.Temperature)
}

// ConvertLength converts a length to the system's unit.
func (s *System) ConvertLength(v float64, from string) (float64, error) {
	return Distance.Convert(v, &from, &s.Length)
}

// ConvertAccumulatedPrecipitation converts a precipitation depth.
func (s *System) ConvertAccumulatedPrecipitation(v float64, from string) (float64, error) {
	return Distance.Convert(v, &from, &s.AccumulatedPrecipitation)
}

// ConvertArea converts an area to the system's unit.
func (s *System) ConvertArea(v float64, from string) (float64, error) {
	return Area.Convert(v, &from, &s.Area)
}

// ConvertPressure converts a pressure to the system's unit.
func (s *System) ConvertPressure(v float64, from string) (float64, error) {
	return Pressure.Convert(v, &from, &s.Pressure)
}

// ConvertWindSpeed converts a wind speed to the system's unit.
func (s *System) ConvertWindSpeed(v float64, from string) (float64, error) {
	return Speed.Convert(v, &from, &s.WindSpeed)
}

// ConvertVolume converts a volume to the system's unit.
func (s *System) ConvertVolume(v float64, from string) (float64, error) {
	return Volume.Convert(v, &from, &s.Volume)
}

// SystemFor returns the unit system for a key (get_unit_system).
func SystemFor(k string) (*System, error) {
	switch k {
	case SystemUSCustomary:
		return USCustomary, nil
	case SystemMetric:
		return Metric, nil
	}
	return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("`%s` is not a valid unit system key", k)}
}

// ValidateSystem is validate_unit_system: lower-cases the key and maps the
// deprecated "imperial" to "us_customary".
func ValidateSystem(v string) (string, bool) {
	v = strings.ToLower(v)
	if v == systemImperialName {
		v = SystemUSCustomary
	}
	return v, v == SystemMetric || v == SystemUSCustomary
}

var allPressure = []string{PressureMillipascal, PressurePa, PressureHpa, PressureKpa, PressureBar, PressureCbar,
	PressureMbar, PressureMmhg, PressureInhg, PressureInh2o, PressurePsi, PressureAtm}

var allSpeed = []string{SpeedBeaufort, SpeedFeetPerSecond, SpeedInchesPerSecond, SpeedMetersPerMinute,
	SpeedMetersPerSecond, SpeedKilometersPerHour, SpeedKnots, SpeedMilesPerHour, SpeedMillimetersPerSecond}

type conv = map[[2]string]string

func must(s *System, err error) *System {
	if err != nil {
		panic(err)
	}
	return s
}

func metricConversions() conv {
	c := conv{}
	for _, u := range allPressure {
		if u != PressureHpa {
			c[[2]string{"atmospheric_pressure", u}] = PressureHpa
		}
	}
	maps.Copy(c, (conv{
		{"area", AreaSquareInches}:                               AreaSquareCentimeters,
		{"area", AreaSquareFeet}:                                 AreaSquareMeters,
		{"area", AreaSquareMiles}:                                AreaSquareKilometers,
		{"area", AreaSquareYards}:                                AreaSquareMeters,
		{"area", AreaAcres}:                                      AreaHectares,
		{"distance", LengthFeet}:                                 LengthMeters,
		{"distance", LengthInches}:                               LengthMillimeters,
		{"distance", LengthMiles}:                                LengthKilometers,
		{"distance", LengthNauticalMiles}:                        LengthKilometers,
		{"distance", LengthYards}:                                LengthMeters,
		{"gas", VolumeCentumCubicFeet}:                           VolumeCubicMeters,
		{"gas", VolumeCubicFeet}:                                 VolumeCubicMeters,
		{"gas", VolumeMilleCubicFeet}:                            VolumeCubicMeters,
		{"precipitation", LengthInches}:                          LengthMillimeters,
		{"precipitation_intensity", VolumetricFluxInchesPerDay}:  VolumetricFluxMillimetersPerDay,
		{"precipitation_intensity", VolumetricFluxInchesPerHour}: VolumetricFluxMillimetersPerHour,
		{"pressure", PressurePsi}:                                PressureKpa,
		{"pressure", PressureInhg}:                               PressureHpa,
		{"pressure", PressureInh2o}:                              PressureKpa,
		{"radon", RadiationConcentrationPicocuriesPerLiter}:      RadiationConcentrationBecquerelPerCubicMeter,
		{"speed", SpeedFeetPerSecond}:                            SpeedKilometersPerHour,
		{"speed", SpeedInchesPerSecond}:                          SpeedMillimetersPerSecond,
		{"speed", SpeedMilesPerHour}:                             SpeedKilometersPerHour,
		{"speed", VolumetricFluxInchesPerDay}:                    VolumetricFluxMillimetersPerDay,
		{"speed", VolumetricFluxInchesPerHour}:                   VolumetricFluxMillimetersPerHour,
		{"volume", VolumeCentumCubicFeet}:                        VolumeCubicMeters,
		{"volume", VolumeCubicFeet}:                              VolumeCubicMeters,
		{"volume", VolumeFluidOunces}:                            VolumeMilliliters,
		{"volume", VolumeGallons}:                                VolumeLiters,
		{"volume", VolumeMilleCubicFeet}:                         VolumeCubicMeters,
		{"volume_flow_rate", VolumeFlowRateCubicFeetPerMinute}:   VolumeFlowRateCubicMetersPerMinute,
		{"volume_flow_rate", VolumeFlowRateGallonsPerMinute}:     VolumeFlowRateLitersPerMinute,
		{"volume_flow_rate", VolumeFlowRateGallonsPerHour}:       VolumeFlowRateLitersPerHour,
		{"volume_flow_rate", VolumeFlowRateGallonsPerDay}:        VolumeFlowRateLitersPerHour,
		{"water", VolumeCentumCubicFeet}:                         VolumeCubicMeters,
		{"water", VolumeCubicFeet}:                               VolumeCubicMeters,
		{"water", VolumeGallons}:                                 VolumeLiters,
		{"water", VolumeMilleCubicFeet}:                          VolumeCubicMeters,
	}))
	for _, u := range allSpeed {
		if u != SpeedKilometersPerHour && u != SpeedKnots {
			c[[2]string{"wind_speed", u}] = SpeedKilometersPerHour
		}
	}
	return c
}

func usCustomaryConversions() conv {
	c := conv{}
	for _, u := range allPressure {
		if u != PressureInhg {
			c[[2]string{"atmospheric_pressure", u}] = PressureInhg
		}
	}
	maps.Copy(c, (conv{
		{"area", AreaSquareMeters}:                                    AreaSquareFeet,
		{"area", AreaSquareCentimeters}:                               AreaSquareInches,
		{"area", AreaSquareMillimeters}:                               AreaSquareInches,
		{"area", AreaSquareKilometers}:                                AreaSquareMiles,
		{"area", AreaHectares}:                                        AreaAcres,
		{"distance", LengthCentimeters}:                               LengthInches,
		{"distance", LengthKilometers}:                                LengthMiles,
		{"distance", LengthMeters}:                                    LengthFeet,
		{"distance", LengthMillimeters}:                               LengthInches,
		{"gas", VolumeCubicMeters}:                                    VolumeCubicFeet,
		{"gas", VolumeLiters}:                                         VolumeCubicFeet,
		{"precipitation", LengthCentimeters}:                          LengthInches,
		{"precipitation", LengthMillimeters}:                          LengthInches,
		{"precipitation_intensity", VolumetricFluxMillimetersPerDay}:  VolumetricFluxInchesPerDay,
		{"precipitation_intensity", VolumetricFluxMillimetersPerHour}: VolumetricFluxInchesPerHour,
		{"pressure", PressureMbar}:                                    PressurePsi,
		{"pressure", PressureCbar}:                                    PressurePsi,
		{"pressure", PressureBar}:                                     PressurePsi,
		{"pressure", PressureMillipascal}:                             PressurePsi,
		{"pressure", PressurePa}:                                      PressurePsi,
		{"pressure", PressureHpa}:                                     PressurePsi,
		{"pressure", PressureKpa}:                                     PressurePsi,
		{"pressure", PressureMmhg}:                                    PressureInhg,
		{"pressure", PressureInh2o}:                                   PressurePsi,
		{"pressure", PressureAtm}:                                     PressurePsi,
		{"radon", RadiationConcentrationBecquerelPerCubicMeter}:       RadiationConcentrationPicocuriesPerLiter,
		{"speed", SpeedMetersPerMinute}:                               SpeedInchesPerSecond,
		{"speed", SpeedMetersPerSecond}:                               SpeedMilesPerHour,
		{"speed", SpeedMillimetersPerSecond}:                          SpeedInchesPerSecond,
		{"speed", SpeedKilometersPerHour}:                             SpeedMilesPerHour,
		{"speed", VolumetricFluxMillimetersPerDay}:                    VolumetricFluxInchesPerDay,
		{"speed", VolumetricFluxMillimetersPerHour}:                   VolumetricFluxInchesPerHour,
		{"volume", VolumeCubicMeters}:                                 VolumeCubicFeet,
		{"volume", VolumeLiters}:                                      VolumeGallons,
		{"volume", VolumeMilliliters}:                                 VolumeFluidOunces,
		{"volume_flow_rate", VolumeFlowRateCubicMetersPerMinute}:      VolumeFlowRateCubicFeetPerMinute,
		{"volume_flow_rate", VolumeFlowRateCubicMetersPerHour}:        VolumeFlowRateCubicFeetPerMinute,
		{"volume_flow_rate", VolumeFlowRateCubicMetersPerSecond}:      VolumeFlowRateCubicFeetPerMinute,
		{"volume_flow_rate", VolumeFlowRateLitersPerMinute}:           VolumeFlowRateGallonsPerMinute,
		{"volume_flow_rate", VolumeFlowRateLitersPerHour}:             VolumeFlowRateGallonsPerHour,
		{"volume_flow_rate", VolumeFlowRateLitersPerSecond}:           VolumeFlowRateGallonsPerMinute,
		{"volume_flow_rate", VolumeFlowRateMillilitersPerSecond}:      VolumeFlowRateGallonsPerMinute,
		{"water", VolumeCubicMeters}:                                  VolumeCubicFeet,
		{"water", VolumeLiters}:                                       VolumeGallons,
	}))
	for _, u := range allSpeed {
		if u != SpeedKnots && u != SpeedMilesPerHour {
			c[[2]string{"wind_speed", u}] = SpeedMilesPerHour
		}
	}
	return c
}

// Metric is METRIC_SYSTEM.
var Metric = must(NewSystem(SystemMetric, System{
	AccumulatedPrecipitation: PrecipitationDepthMillimeters,
	Area:                     AreaSquareMeters,
	Length:                   LengthKilometers,
	Mass:                     MassGrams,
	Pressure:                 PressurePa,
	Temperature:              TemperatureCelsius,
	Volume:                   VolumeLiters,
	WindSpeed:                SpeedMetersPerSecond,
}, metricConversions()))

// USCustomary is US_CUSTOMARY_SYSTEM.
var USCustomary = must(NewSystem(SystemUSCustomary, System{
	AccumulatedPrecipitation: PrecipitationDepthInches,
	Area:                     AreaSquareFeet,
	Length:                   LengthMiles,
	Mass:                     MassPounds,
	Pressure:                 PressurePsi,
	Temperature:              TemperatureFahrenheit,
	Volume:                   VolumeGallons,
	WindSpeed:                SpeedMilesPerHour,
}, usCustomaryConversions()))

// The configured unit system of each instance (hass.config.units). hago's
// core has no unit system yet; components read it with For.
var (
	systemsMu sync.Mutex
	systems   = map[*core.Hass]*System{}
)

// For returns the instance's unit system (metric unless set).
func For(h *core.Hass) *System {
	systemsMu.Lock()
	defer systemsMu.Unlock()
	if s, ok := systems[h]; ok {
		return s
	}
	return Metric
}

// SetFor sets the instance's unit system.
func SetFor(h *core.Hass, s *System) {
	systemsMu.Lock()
	defer systemsMu.Unlock()
	systems[h] = s
}
