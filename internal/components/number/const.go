package number

import (
	"time"

	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// Domain is the number domain.
const Domain = "number"

// ScanInterval is the polling interval of number platforms.
const ScanInterval = 30 * time.Second

// MinTimeBetweenScans is MIN_TIME_BETWEEN_SCANS.
const MinTimeBetweenScans = 10 * time.Second

// Attribute names and service.
const (
	AttrValue       = "value"
	AttrMin         = "min"
	AttrMax         = "max"
	AttrStep        = "step"
	AttrMode        = "mode"
	ServiceSetValue = "set_value"
)

// Defaults.
const (
	DefaultMinValue = 0.0
	DefaultMaxValue = 100.0
	DefaultStep     = 1.0
)

// Modes (NumberMode).
const (
	ModeAuto   = "auto"
	ModeBox    = "box"
	ModeSlider = "slider"
)

// Device classes.
const (
	DeviceClassAbsoluteHumidity              = "absolute_humidity"
	DeviceClassApparentPower                 = "apparent_power"
	DeviceClassAqi                           = "aqi"
	DeviceClassArea                          = "area"
	DeviceClassAtmosphericPressure           = "atmospheric_pressure"
	DeviceClassBattery                       = "battery"
	DeviceClassBloodGlucoseConcentration     = "blood_glucose_concentration"
	DeviceClassCo                            = "carbon_monoxide"
	DeviceClassCo2                           = "carbon_dioxide"
	DeviceClassConductivity                  = "conductivity"
	DeviceClassCurrent                       = "current"
	DeviceClassDataRate                      = "data_rate"
	DeviceClassDataSize                      = "data_size"
	DeviceClassDistance                      = "distance"
	DeviceClassDuration                      = "duration"
	DeviceClassEnergy                        = "energy"
	DeviceClassEnergyDistance                = "energy_distance"
	DeviceClassEnergyStorage                 = "energy_storage"
	DeviceClassFrequency                     = "frequency"
	DeviceClassGas                           = "gas"
	DeviceClassHumidity                      = "humidity"
	DeviceClassIlluminance                   = "illuminance"
	DeviceClassIrradiance                    = "irradiance"
	DeviceClassMoisture                      = "moisture"
	DeviceClassMonetary                      = "monetary"
	DeviceClassNitrogenDioxide               = "nitrogen_dioxide"
	DeviceClassNitrogenMonoxide              = "nitrogen_monoxide"
	DeviceClassNitrousOxide                  = "nitrous_oxide"
	DeviceClassOzone                         = "ozone"
	DeviceClassPh                            = "ph"
	DeviceClassPm1                           = "pm1"
	DeviceClassPm10                          = "pm10"
	DeviceClassPm25                          = "pm25"
	DeviceClassPm4                           = "pm4"
	DeviceClassPowerFactor                   = "power_factor"
	DeviceClassPower                         = "power"
	DeviceClassPrecipitation                 = "precipitation"
	DeviceClassPrecipitationIntensity        = "precipitation_intensity"
	DeviceClassPressure                      = "pressure"
	DeviceClassRadon                         = "radon"
	DeviceClassReactiveEnergy                = "reactive_energy"
	DeviceClassReactivePower                 = "reactive_power"
	DeviceClassSignalStrength                = "signal_strength"
	DeviceClassSoundPressure                 = "sound_pressure"
	DeviceClassSpeed                         = "speed"
	DeviceClassSulphurDioxide                = "sulphur_dioxide"
	DeviceClassTemperature                   = "temperature"
	DeviceClassTemperatureDelta              = "temperature_delta"
	DeviceClassVolatileOrganicCompounds      = "volatile_organic_compounds"
	DeviceClassVolatileOrganicCompoundsParts = "volatile_organic_compounds_parts"
	DeviceClassVoltage                       = "voltage"
	DeviceClassVolume                        = "volume"
	DeviceClassVolumeStorage                 = "volume_storage"
	DeviceClassVolumeFlowRate                = "volume_flow_rate"
	DeviceClassWater                         = "water"
	DeviceClassWeight                        = "weight"
	DeviceClassWindDirection                 = "wind_direction"
	DeviceClassWindSpeed                     = "wind_speed"
)

// DeviceClasses lists the device classes (DEVICE_CLASSES).
var DeviceClasses = []string{DeviceClassAbsoluteHumidity, DeviceClassApparentPower, DeviceClassAqi, DeviceClassArea, DeviceClassAtmosphericPressure, DeviceClassBattery, DeviceClassBloodGlucoseConcentration, DeviceClassCo, DeviceClassCo2, DeviceClassConductivity, DeviceClassCurrent, DeviceClassDataRate, DeviceClassDataSize, DeviceClassDistance, DeviceClassDuration, DeviceClassEnergy, DeviceClassEnergyDistance, DeviceClassEnergyStorage, DeviceClassFrequency, DeviceClassGas, DeviceClassHumidity, DeviceClassIlluminance, DeviceClassIrradiance, DeviceClassMoisture, DeviceClassMonetary, DeviceClassNitrogenDioxide, DeviceClassNitrogenMonoxide, DeviceClassNitrousOxide, DeviceClassOzone, DeviceClassPh, DeviceClassPm1, DeviceClassPm10, DeviceClassPm25, DeviceClassPm4, DeviceClassPowerFactor, DeviceClassPower, DeviceClassPrecipitation, DeviceClassPrecipitationIntensity, DeviceClassPressure, DeviceClassRadon, DeviceClassReactiveEnergy, DeviceClassReactivePower, DeviceClassSignalStrength, DeviceClassSoundPressure, DeviceClassSpeed, DeviceClassSulphurDioxide, DeviceClassTemperature, DeviceClassTemperatureDelta, DeviceClassVolatileOrganicCompounds, DeviceClassVolatileOrganicCompoundsParts, DeviceClassVoltage, DeviceClassVolume, DeviceClassVolumeStorage, DeviceClassVolumeFlowRate, DeviceClassWater, DeviceClassWeight, DeviceClassWindDirection, DeviceClassWindSpeed}

// UnitConverters is UNIT_CONVERTERS.
var UnitConverters = map[string]*units.Converter{
	DeviceClassApparentPower:                 units.ApparentPower,
	DeviceClassAbsoluteHumidity:              units.MassVolumeConcentration,
	DeviceClassArea:                          units.Area,
	DeviceClassAtmosphericPressure:           units.Pressure,
	DeviceClassBloodGlucoseConcentration:     units.BloodGlucoseConcentration,
	DeviceClassCo:                            units.CarbonMonoxideConcentration,
	DeviceClassConductivity:                  units.Conductivity,
	DeviceClassCurrent:                       units.ElectricCurrent,
	DeviceClassDataRate:                      units.DataRate,
	DeviceClassDataSize:                      units.Information,
	DeviceClassDistance:                      units.Distance,
	DeviceClassDuration:                      units.Duration,
	DeviceClassEnergy:                        units.Energy,
	DeviceClassEnergyDistance:                units.EnergyDistance,
	DeviceClassEnergyStorage:                 units.Energy,
	DeviceClassFrequency:                     units.Frequency,
	DeviceClassGas:                           units.Volume,
	DeviceClassNitrogenDioxide:               units.NitrogenDioxideConcentration,
	DeviceClassNitrogenMonoxide:              units.NitrogenMonoxideConcentration,
	DeviceClassOzone:                         units.OzoneConcentration,
	DeviceClassPower:                         units.Power,
	DeviceClassPowerFactor:                   units.UnitlessRatio,
	DeviceClassPrecipitation:                 units.Distance,
	DeviceClassPrecipitationIntensity:        units.Speed,
	DeviceClassPressure:                      units.Pressure,
	DeviceClassRadon:                         units.RadiationConcentration,
	DeviceClassReactiveEnergy:                units.ReactiveEnergy,
	DeviceClassReactivePower:                 units.ReactivePower,
	DeviceClassSulphurDioxide:                units.SulphurDioxideConcentration,
	DeviceClassSpeed:                         units.Speed,
	DeviceClassTemperature:                   units.Temperature,
	DeviceClassTemperatureDelta:              units.TemperatureDelta,
	DeviceClassVolatileOrganicCompounds:      units.MassVolumeConcentration,
	DeviceClassVolatileOrganicCompoundsParts: units.UnitlessRatio,
	DeviceClassVoltage:                       units.ElectricPotential,
	DeviceClassVolume:                        units.Volume,
	DeviceClassVolumeStorage:                 units.Volume,
	DeviceClassVolumeFlowRate:                units.VolumeFlowRate,
	DeviceClassWater:                         units.Volume,
	DeviceClassWeight:                        units.Mass,
	DeviceClassWindSpeed:                     units.Speed,
}

// DeviceClassUnits is DEVICE_CLASS_UNITS, in Python's set iteration order
// (PYTHONHASHSEED=0), which the warnings print.
var DeviceClassUnits = map[string][]*string{
	DeviceClassAbsoluteHumidity:              {new(units.DensityGramsPerCubicMeter), new(units.DensityMilligramsPerCubicMeter)},
	DeviceClassApparentPower:                 {new(units.ApparentPowerVoltAmpere), new(units.ApparentPowerKiloVoltAmpere), new(units.ApparentPowerMillivoltAmpere)},
	DeviceClassAqi:                           {nil},
	DeviceClassArea:                          {new(units.AreaSquareMiles), new(units.AreaSquareMillimeters), new(units.AreaSquareMeters), new(units.AreaSquareKilometers), new(units.AreaHectares), new(units.AreaSquareYards), new(units.AreaSquareFeet), new(units.AreaAcres), new(units.AreaSquareInches), new(units.AreaSquareCentimeters)},
	DeviceClassAtmosphericPressure:           {new(units.PressureMbar), new(units.PressurePsi), new(units.PressureBar), new(units.PressureInhg), new(units.PressureCbar), new(units.PressureHpa), new(units.PressureMmhg), new(units.PressurePa), new(units.PressureAtm), new(units.PressureInh2o), new(units.PressureMillipascal), new(units.PressureKpa)},
	DeviceClassBattery:                       {new(units.RatioPercentage)},
	DeviceClassBloodGlucoseConcentration:     {new(units.BloodGlucoseConcentrationMillimolePerLiter), new(units.BloodGlucoseConcentrationMilligramsPerDeciliter)},
	DeviceClassCo:                            {new(units.RatioPartsPerBillion), new(units.DensityMicrogramsPerCubicMeter), new(units.RatioPartsPerMillion), new(units.DensityMilligramsPerCubicMeter)},
	DeviceClassCo2:                           {new(units.RatioPartsPerMillion)},
	DeviceClassConductivity:                  {new(units.ConductivityMicrosiemensPerCm), new(units.ConductivityMillisiemensPerCm), new(units.ConductivitySiemensPerCm)},
	DeviceClassCurrent:                       {new(units.ElectricCurrentMicroampere), new(units.ElectricCurrentAmpere), new(units.ElectricCurrentMilliampere)},
	DeviceClassDataRate:                      {new(units.DataRateBytesPerSecond), new(units.DataRateGigabitsPerSecond), new(units.DataRateMegabytesPerSecond), new(units.DataRateKilobytesPerSecond), new(units.DataRateGigabytesPerSecond), new(units.DataRateGibibytesPerSecond), new(units.DataRateBitsPerSecond), new(units.DataRateKilobitsPerSecond), new(units.DataRateMebibytesPerSecond), new(units.DataRateMegabitsPerSecond), new(units.DataRateKibibytesPerSecond)},
	DeviceClassDataSize:                      {new(units.InformationGibibytes), new(units.InformationTebibytes), new(units.InformationGigabytes), new(units.InformationYobibytes), new(units.InformationBytes), new(units.InformationMebibytes), new(units.InformationPebibytes), new(units.InformationYottabytes), new(units.InformationExbibytes), new(units.InformationZettabytes), new(units.InformationMegabits), new(units.InformationZebibytes), new(units.InformationKilobits), new(units.InformationKibibytes), new(units.InformationPetabytes), new(units.InformationTerabytes), new(units.InformationMegabytes), new(units.InformationBits), new(units.InformationGigabits), new(units.InformationExabytes), new(units.InformationKilobytes)},
	DeviceClassDistance:                      {new(units.LengthInches), new(units.LengthFeet), new(units.LengthCentimeters), new(units.LengthYards), new(units.LengthNauticalMiles), new(units.LengthMeters), new(units.LengthKilometers), new(units.LengthMiles), new(units.LengthMillimeters)},
	DeviceClassDuration:                      {new(units.TimeDays), new(units.TimeMilliseconds), new(units.TimeMinutes), new(units.TimeSeconds), new(units.TimeHours), new(units.TimeMicroseconds)},
	DeviceClassEnergy:                        {new(units.EnergyJoule), new(units.EnergyGigaWattHour), new(units.EnergyCalorie), new(units.EnergyKiloCalorie), new(units.EnergyKiloWattHour), new(units.EnergyTeraWattHour), new(units.EnergyGigaCalorie), new(units.EnergyMilliwattHour), new(units.EnergyKiloJoule), new(units.EnergyGigaJoule), new(units.EnergyMegaJoule), new(units.EnergyWattHour), new(units.EnergyTherm), new(units.EnergyMegaWattHour), new(units.EnergyMegaCalorie)},
	DeviceClassEnergyDistance:                {new(units.EnergyDistanceKiloWattHourPer100Km), new(units.EnergyDistanceWattHourPerKm), new(units.EnergyDistanceKmPerKiloWattHour), new(units.EnergyDistanceMilesPerKiloWattHour)},
	DeviceClassEnergyStorage:                 {new(units.EnergyJoule), new(units.EnergyGigaWattHour), new(units.EnergyCalorie), new(units.EnergyKiloCalorie), new(units.EnergyKiloWattHour), new(units.EnergyTeraWattHour), new(units.EnergyGigaCalorie), new(units.EnergyMilliwattHour), new(units.EnergyKiloJoule), new(units.EnergyGigaJoule), new(units.EnergyMegaJoule), new(units.EnergyWattHour), new(units.EnergyTherm), new(units.EnergyMegaWattHour), new(units.EnergyMegaCalorie)},
	DeviceClassFrequency:                     {new(units.FrequencyHertz), new(units.FrequencyMegahertz), new(units.FrequencyMillihertz), new(units.FrequencyGigahertz), new(units.FrequencyKilohertz)},
	DeviceClassGas:                           {new(units.VolumeCubicMeters), new(units.VolumeMilleCubicFeet), new(units.VolumeLiters), new(units.VolumeCubicFeet), new(units.VolumeCentumCubicFeet)},
	DeviceClassHumidity:                      {new(units.RatioPercentage)},
	DeviceClassIlluminance:                   {new(units.LightLux)},
	DeviceClassIrradiance:                    {new(units.IrradianceBtusPerHourSquareFoot), new(units.IrradianceWattsPerSquareMeter)},
	DeviceClassMoisture:                      {new(units.RatioPercentage)},
	DeviceClassNitrogenDioxide:               {new(units.RatioPartsPerBillion), new(units.RatioPartsPerMillion), new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassNitrogenMonoxide:              {new(units.RatioPartsPerBillion), new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassNitrousOxide:                  {new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassOzone:                         {new(units.RatioPartsPerBillion), new(units.RatioPartsPerMillion), new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassPh:                            {nil},
	DeviceClassPm1:                           {new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassPm10:                          {new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassPm25:                          {new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassPm4:                           {new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassPowerFactor:                   {nil, new(units.RatioPercentage)},
	DeviceClassPower:                         {new(units.PowerKiloWatt), new(units.PowerGigaWatt), new(units.PowerTeraWatt), new(units.PowerMilliwatt), new(units.PowerWatt), new(units.PowerMegaWatt)},
	DeviceClassPrecipitation:                 {new(units.PrecipitationDepthCentimeters), new(units.PrecipitationDepthInches), new(units.PrecipitationDepthMillimeters)},
	DeviceClassPrecipitationIntensity:        {new(units.VolumetricFluxInchesPerHour), new(units.VolumetricFluxMillimetersPerDay), new(units.VolumetricFluxMillimetersPerHour), new(units.VolumetricFluxInchesPerDay)},
	DeviceClassPressure:                      {new(units.PressureMbar), new(units.PressurePsi), new(units.PressureBar), new(units.PressureInhg), new(units.PressureCbar), new(units.PressureHpa), new(units.PressureMmhg), new(units.PressurePa), new(units.PressureAtm), new(units.PressureInh2o), new(units.PressureMillipascal), new(units.PressureKpa)},
	DeviceClassRadon:                         {new(units.RadiationConcentrationPicocuriesPerLiter), new(units.RadiationConcentrationBecquerelPerCubicMeter)},
	DeviceClassReactiveEnergy:                {new(units.ReactiveEnergyKiloVoltAmpereReactiveHour), new(units.ReactiveEnergyVoltAmpereReactiveHour)},
	DeviceClassReactivePower:                 {new(units.ReactivePowerVoltAmpereReactive), new(units.ReactivePowerKiloVoltAmpereReactive), new(units.ReactivePowerMillivoltAmpereReactive)},
	DeviceClassSignalStrength:                {new(units.SignalStrengthDecibels), new(units.SignalStrengthDecibelsMilliwatt)},
	DeviceClassSoundPressure:                 {new(units.SoundPressureDecibel), new(units.SoundPressureWeightedDecibelA)},
	DeviceClassSpeed:                         {new(units.SpeedKnots), new(units.SpeedMetersPerSecond), new(units.SpeedInchesPerSecond), new(units.SpeedKilometersPerHour), new(units.SpeedFeetPerSecond), new(units.VolumetricFluxMillimetersPerDay), new(units.VolumetricFluxInchesPerDay), new(units.VolumetricFluxInchesPerHour), new(units.SpeedMilesPerHour), new(units.VolumetricFluxMillimetersPerHour), new(units.SpeedMetersPerMinute), new(units.SpeedMillimetersPerSecond), new(units.SpeedBeaufort)},
	DeviceClassSulphurDioxide:                {new(units.RatioPartsPerBillion), new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassTemperature:                   {new(units.TemperatureCelsius), new(units.TemperatureKelvin), new(units.TemperatureFahrenheit)},
	DeviceClassTemperatureDelta:              {new(units.TemperatureCelsius), new(units.TemperatureKelvin), new(units.TemperatureFahrenheit)},
	DeviceClassVolatileOrganicCompounds:      {new(units.DensityMilligramsPerCubicMeter), new(units.DensityMicrogramsPerCubicMeter)},
	DeviceClassVolatileOrganicCompoundsParts: {new(units.RatioPartsPerBillion), new(units.RatioPartsPerMillion)},
	DeviceClassVoltage:                       {new(units.ElectricPotentialMegavolt), new(units.ElectricPotentialMillivolt), new(units.ElectricPotentialKilovolt), new(units.ElectricPotentialVolt), new(units.ElectricPotentialMicrovolt)},
	DeviceClassVolume:                        {new(units.VolumeCubicMeters), new(units.VolumeFluidOunces), new(units.VolumeMilleCubicFeet), new(units.VolumeMilliliters), new(units.VolumeLiters), new(units.VolumeCubicFeet), new(units.VolumeGallons), new(units.VolumeCentumCubicFeet)},
	DeviceClassVolumeStorage:                 {new(units.VolumeCubicMeters), new(units.VolumeFluidOunces), new(units.VolumeMilleCubicFeet), new(units.VolumeMilliliters), new(units.VolumeLiters), new(units.VolumeCubicFeet), new(units.VolumeGallons), new(units.VolumeCentumCubicFeet)},
	DeviceClassVolumeFlowRate:                {new(units.VolumeFlowRateLitersPerMinute), new(units.VolumeFlowRateCubicMetersPerHour), new(units.VolumeFlowRateGallonsPerDay), new(units.VolumeFlowRateCubicMetersPerMinute), new(units.VolumeFlowRateGallonsPerHour), new(units.VolumeFlowRateGallonsPerMinute), new(units.VolumeFlowRateLitersPerSecond), new(units.VolumeFlowRateLitersPerHour), new(units.VolumeFlowRateMillilitersPerSecond), new(units.VolumeFlowRateCubicFeetPerMinute), new(units.VolumeFlowRateCubicMetersPerSecond)},
	DeviceClassWater:                         {new(units.VolumeCubicMeters), new(units.VolumeMilleCubicFeet), new(units.VolumeLiters), new(units.VolumeCubicFeet), new(units.VolumeGallons), new(units.VolumeCentumCubicFeet)},
	DeviceClassWeight:                        {new(units.MassMicrograms), new(units.MassMilligrams), new(units.MassGrams), new(units.MassKilograms), new(units.MassStones), new(units.MassPounds), new(units.MassOunces)},
	DeviceClassWindDirection:                 {new(units.Degree)},
	DeviceClassWindSpeed:                     {new(units.SpeedKnots), new(units.SpeedMetersPerSecond), new(units.SpeedInchesPerSecond), new(units.SpeedKilometersPerHour), new(units.SpeedFeetPerSecond), new(units.SpeedMilesPerHour), new(units.SpeedMetersPerMinute), new(units.SpeedMillimetersPerSecond), new(units.SpeedBeaufort)},
}

// AmbiguousUnits is AMBIGUOUS_UNITS.
var AmbiguousUnits = map[string]string{
	"\u00b5Sv/h":     "μSv/h",
	"\u00b5S/cm":     units.ConductivityMicrosiemensPerCm,
	"\u00b5V":        units.ElectricPotentialMicrovolt,
	"\u00b5g/ft³":    units.DensityMicrogramsPerCubicFoot,
	"\u00b5g/m³":     units.DensityMicrogramsPerCubicMeter,
	"\u00b5mol/s⋅m²": "μmol/s⋅m²",
	"\u00b5g":        units.MassMicrograms,
	"\u00b5s":        units.TimeMicroseconds,
	"mVAr":           units.ReactivePowerMillivoltAmpereReactive,
	"VAr":            units.ReactivePowerVoltAmpereReactive,
	"kVAr":           units.ReactivePowerKiloVoltAmpereReactive,
	"VArh":           units.ReactiveEnergyVoltAmpereReactiveHour,
	"kVArh":          units.ReactiveEnergyKiloVoltAmpereReactiveHour,
}

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceStrEnum("NumberDeviceClass",
	map[string]string{"carbon_dioxide": "CO2", "carbon_monoxide": "CO"}, DeviceClasses...))
