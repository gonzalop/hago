package units

// The converter classes of unit_conversion.py. _UNIT_CONVERSION ratios are
// written as in Python; Python ints are exact in float64.

func all(units ...string) []*string { return us(units...) }

// ApparentPower is ApparentPowerConverter.
var ApparentPower = newConverter("ApparentPowerConverter", "apparent_power", kindBase, []ratio{
	r(ApparentPowerMillivoltAmpere, 1*1000),
	r(ApparentPowerVoltAmpere, 1),
	r(ApparentPowerKiloVoltAmpere, 1.0/1000),
}, all(ApparentPowerMillivoltAmpere, ApparentPowerVoltAmpere, ApparentPowerKiloVoltAmpere))

// Area is AreaConverter.
var Area = newConverter("AreaConverter", "area", kindBase, []ratio{
	r(AreaSquareMeters, 1),
	r(AreaSquareCentimeters, 1/cm2ToM2),
	r(AreaSquareMillimeters, 1/mm2ToM2),
	r(AreaSquareKilometers, 1/km2ToM2),
	r(AreaSquareInches, 1/in2ToM2),
	r(AreaSquareFeet, 1/ft2ToM2),
	r(AreaSquareYards, 1/yd2ToM2),
	r(AreaSquareMiles, 1/mi2ToM2),
	r(AreaAcres, 1/acreToM2),
	r(AreaHectares, 1/hectareToM2),
}, all(AreaSquareMeters, AreaSquareCentimeters, AreaSquareKilometers, AreaSquareMillimeters,
	AreaSquareInches, AreaSquareFeet, AreaSquareYards, AreaSquareMiles, AreaAcres, AreaHectares))

// BloodGlucoseConcentration is BloodGlucoseConcentrationConverter.
var BloodGlucoseConcentration = newConverter("BloodGlucoseConcentrationConverter", "blood_glucose_concentration", kindBase, []ratio{
	r(BloodGlucoseConcentrationMilligramsPerDeciliter, glucoseMolarMass/10),
	r(BloodGlucoseConcentrationMillimolePerLiter, 1),
}, all(BloodGlucoseConcentrationMilligramsPerDeciliter, BloodGlucoseConcentrationMillimolePerLiter))

// CarbonMonoxideConcentration is CarbonMonoxideConcentrationConverter.
var CarbonMonoxideConcentration = newConverter("CarbonMonoxideConcentrationConverter", "carbon_monoxide", kindBase, []ratio{
	r(RatioPartsPerBillion, 1e9),
	r(RatioPartsPerMillion, 1e6),
	r(DensityMilligramsPerCubicMeter, carbonMonoxideMolarMass/ambientIdealGasMolarVol*1e3),
	r(DensityMicrogramsPerCubicMeter, carbonMonoxideMolarMass/ambientIdealGasMolarVol*1e6),
}, all(RatioPartsPerBillion, RatioPartsPerMillion, DensityMilligramsPerCubicMeter, DensityMicrogramsPerCubicMeter))

// Conductivity is ConductivityConverter.
var Conductivity = newConverter("ConductivityConverter", "conductivity", kindBase, []ratio{
	r(ConductivityMicrosiemensPerCm, 1),
	r(ConductivityMillisiemensPerCm, 1e-3),
	r(ConductivitySiemensPerCm, 1e-6),
}, all(ConductivitySiemensPerCm, ConductivityMicrosiemensPerCm, ConductivityMillisiemensPerCm))

// DataRate is DataRateConverter.
var DataRate = newConverter("DataRateConverter", "data_rate", kindBase, []ratio{
	r(DataRateBitsPerSecond, 1),
	r(DataRateKilobitsPerSecond, 1/1e3),
	r(DataRateMegabitsPerSecond, 1/1e6),
	r(DataRateGigabitsPerSecond, 1/1e9),
	r(DataRateBytesPerSecond, 1.0/8),
	r(DataRateKilobytesPerSecond, 1/8e3),
	r(DataRateMegabytesPerSecond, 1/8e6),
	r(DataRateGigabytesPerSecond, 1/8e9),
	r(DataRateKibibytesPerSecond, 1.0/(1<<13)),
	r(DataRateMebibytesPerSecond, 1.0/(1<<23)),
	r(DataRateGibibytesPerSecond, 1.0/(1<<33)),
}, all(DataRateBitsPerSecond, DataRateKilobitsPerSecond, DataRateMegabitsPerSecond, DataRateGigabitsPerSecond,
	DataRateBytesPerSecond, DataRateKilobytesPerSecond, DataRateMegabytesPerSecond, DataRateGigabytesPerSecond,
	DataRateKibibytesPerSecond, DataRateMebibytesPerSecond, DataRateGibibytesPerSecond))

// Distance is DistanceConverter.
var Distance = newConverter("DistanceConverter", "distance", kindBase, []ratio{
	r(LengthMeters, 1),
	r(LengthMillimeters, 1/mmToM),
	r(LengthCentimeters, 1/cmToM),
	r(LengthKilometers, 1/kmToM),
	r(LengthInches, 1/inToM),
	r(LengthFeet, 1/footToM),
	r(LengthYards, 1/yardToM),
	r(LengthMiles, 1/mileToM),
	r(LengthNauticalMiles, 1/nauticalMileToM),
}, all(LengthKilometers, LengthMiles, LengthNauticalMiles, LengthFeet, LengthMeters, LengthCentimeters,
	LengthMillimeters, LengthInches, LengthYards))

// Duration is DurationConverter.
var Duration = newConverter("DurationConverter", "duration", kindBase, []ratio{
	r(TimeMicroseconds, 1000000),
	r(TimeMilliseconds, 1000),
	r(TimeSeconds, 1),
	r(TimeMinutes, 1.0/minToSec),
	r(TimeHours, 1.0/hrsToSecs),
	r(TimeDays, 1.0/daysToSecs),
	r(TimeWeeks, 1.0/(7*daysToSecs)),
}, all(TimeMicroseconds, TimeMilliseconds, TimeSeconds, TimeMinutes, TimeHours, TimeDays, TimeWeeks))

// ElectricCurrent is ElectricCurrentConverter.
var ElectricCurrent = newConverter("ElectricCurrentConverter", "electric_current", kindBase, []ratio{
	r(ElectricCurrentAmpere, 1),
	r(ElectricCurrentMilliampere, 1e3),
	r(ElectricCurrentMicroampere, 1e6),
}, all(ElectricCurrentMicroampere, ElectricCurrentMilliampere, ElectricCurrentAmpere))

// Frequency is FrequencyConverter.
var Frequency = newConverter("FrequencyConverter", "frequency", kindBase, []ratio{
	r(FrequencyMillihertz, 1e3),
	r(FrequencyHertz, 1),
	r(FrequencyKilohertz, 1/1e3),
	r(FrequencyMegahertz, 1/1e6),
	r(FrequencyGigahertz, 1/1e9),
}, all(FrequencyMillihertz, FrequencyHertz, FrequencyKilohertz, FrequencyMegahertz, FrequencyGigahertz))

// ElectricPotential is ElectricPotentialConverter.
var ElectricPotential = newConverter("ElectricPotentialConverter", "voltage", kindBase, []ratio{
	r(ElectricPotentialVolt, 1),
	r(ElectricPotentialMillivolt, 1e3),
	r(ElectricPotentialMicrovolt, 1e6),
	r(ElectricPotentialKilovolt, 1/1e3),
	r(ElectricPotentialMegavolt, 1/1e6),
}, all(ElectricPotentialVolt, ElectricPotentialMillivolt, ElectricPotentialMicrovolt, ElectricPotentialKilovolt,
	ElectricPotentialMegavolt))

// Energy is EnergyConverter.
var Energy = newConverter("EnergyConverter", "energy", kindBase, []ratio{
	r(EnergyJoule, whToJ*1e3),
	r(EnergyKiloJoule, whToJ),
	r(EnergyMegaJoule, whToJ/1e3),
	r(EnergyGigaJoule, whToJ/1e6),
	r(EnergyMilliwattHour, 1e6),
	r(EnergyWattHour, 1e3),
	r(EnergyKiloWattHour, 1),
	r(EnergyMegaWattHour, 1/1e3),
	r(EnergyGigaWattHour, 1/1e6),
	r(EnergyTeraWattHour, 1/1e9),
	r(EnergyCalorie, whToCal*1e3),
	r(EnergyKiloCalorie, whToCal),
	r(EnergyMegaCalorie, whToCal/1e3),
	r(EnergyGigaCalorie, whToCal/1e6),
	r(EnergyTherm, whToThermUS*1e3),
}, all(EnergyJoule, EnergyKiloJoule, EnergyMegaJoule, EnergyGigaJoule, EnergyMilliwattHour, EnergyWattHour,
	EnergyKiloWattHour, EnergyMegaWattHour, EnergyGigaWattHour, EnergyTeraWattHour, EnergyCalorie,
	EnergyKiloCalorie, EnergyMegaCalorie, EnergyGigaCalorie, EnergyTherm))

// EnergyDistance is EnergyDistanceConverter.
var EnergyDistance = newConverter("EnergyDistanceConverter", "energy_distance", kindBase, []ratio{
	r(EnergyDistanceKiloWattHourPer100Km, 1),
	r(EnergyDistanceWattHourPerKm, 10),
	r(EnergyDistanceMilesPerKiloWattHour, 100*1000/mileToM),
	r(EnergyDistanceKmPerKiloWattHour, 100),
}, all(EnergyDistanceKiloWattHourPer100Km, EnergyDistanceWattHourPerKm, EnergyDistanceMilesPerKiloWattHour,
	EnergyDistanceKmPerKiloWattHour), EnergyDistanceMilesPerKiloWattHour, EnergyDistanceKmPerKiloWattHour)

// Information is InformationConverter.
var Information = newConverter("InformationConverter", "information", kindBase, []ratio{
	r(InformationBits, 1),
	r(InformationKilobits, 1/1e3),
	r(InformationMegabits, 1/1e6),
	r(InformationGigabits, 1/1e9),
	r(InformationBytes, 1.0/8),
	r(InformationKilobytes, 1/8e3),
	r(InformationMegabytes, 1/8e6),
	r(InformationGigabytes, 1/8e9),
	r(InformationTerabytes, 1/8e12),
	r(InformationPetabytes, 1/8e15),
	r(InformationExabytes, 1/8e18),
	r(InformationZettabytes, 1/8e21),
	r(InformationYottabytes, div(1, 8e24)),
	r(InformationKibibytes, 1.0/(1<<13)),
	r(InformationMebibytes, 1.0/(1<<23)),
	r(InformationGibibytes, 1.0/(1<<33)),
	r(InformationTebibytes, 1.0/(1<<43)),
	r(InformationPebibytes, 1.0/(1<<53)),
	r(InformationExbibytes, 1.0/(1<<63)),
	r(InformationZebibytes, 1.0/(1<<73)),
	r(InformationYobibytes, 1.0/(1<<83)),
}, all(InformationBits, InformationKilobits, InformationMegabits, InformationGigabits, InformationBytes,
	InformationKilobytes, InformationMegabytes, InformationGigabytes, InformationTerabytes,
	InformationPetabytes, InformationExabytes, InformationZettabytes, InformationYottabytes,
	InformationKibibytes, InformationMebibytes, InformationGibibytes, InformationTebibytes,
	InformationPebibytes, InformationExbibytes, InformationZebibytes, InformationYobibytes))

// Mass is MassConverter.
var Mass = newConverter("MassConverter", "mass", kindBase, []ratio{
	r(MassMicrograms, 1*1000*1000),
	r(MassMilligrams, 1*1000),
	r(MassGrams, 1),
	r(MassKilograms, 1.0/1000),
	r(MassOunces, 1/ounceToG),
	r(MassPounds, 1/poundToG),
	r(MassStones, 1/stoneToG),
}, all(MassGrams, MassKilograms, MassMilligrams, MassMicrograms, MassOunces, MassPounds, MassStones))

// MassVolumeConcentration is MassVolumeConcentrationConverter.
var MassVolumeConcentration = newConverter("MassVolumeConcentrationConverter", "concentration", kindBase, []ratio{
	r(DensityMicrogramsPerCubicMeter, 1_000_000.0),
	r(DensityMilligramsPerCubicMeter, 1000.0),
	r(DensityGramsPerCubicMeter, 1.0),
}, all(DensityMicrogramsPerCubicMeter, DensityMilligramsPerCubicMeter, DensityGramsPerCubicMeter))

// NitrogenDioxideConcentration is NitrogenDioxideConcentrationConverter.
var NitrogenDioxideConcentration = newConverter("NitrogenDioxideConcentrationConverter", "nitrogen_dioxide", kindBase, []ratio{
	r(RatioPartsPerBillion, 1e9),
	r(RatioPartsPerMillion, 1e6),
	r(DensityMicrogramsPerCubicMeter, nitrogenDioxideMolarMass/ambientIdealGasMolarVol*1e6),
}, all(RatioPartsPerBillion, RatioPartsPerMillion, DensityMicrogramsPerCubicMeter))

// NitrogenMonoxideConcentration is NitrogenMonoxideConcentrationConverter.
var NitrogenMonoxideConcentration = newConverter("NitrogenMonoxideConcentrationConverter", "nitrogen_monoxide", kindBase, []ratio{
	r(RatioPartsPerBillion, 1e9),
	r(DensityMicrogramsPerCubicMeter, nitrogenMonoxideMolarMass/ambientIdealGasMolarVol*1e6),
}, all(RatioPartsPerBillion, DensityMicrogramsPerCubicMeter))

// OzoneConcentration is OzoneConcentrationConverter.
var OzoneConcentration = newConverter("OzoneConcentrationConverter", "ozone", kindBase, []ratio{
	r(RatioPartsPerBillion, 1e9),
	r(RatioPartsPerMillion, 1e6),
	r(DensityMicrogramsPerCubicMeter, ozoneMolarMass/ambientIdealGasMolarVol*1e6),
}, all(RatioPartsPerBillion, RatioPartsPerMillion, DensityMicrogramsPerCubicMeter))

// Power is PowerConverter.
var Power = newConverter("PowerConverter", "power", kindBase, []ratio{
	r(PowerMilliwatt, 1*1000),
	r(PowerWatt, 1),
	r(PowerKiloWatt, 1.0/1000),
	r(PowerMegaWatt, 1/1e6),
	r(PowerGigaWatt, 1/1e9),
	r(PowerTeraWatt, 1/1e12),
	r(PowerBtuPerHour, div(1, 0.29307107)),
}, all(PowerMilliwatt, PowerWatt, PowerKiloWatt, PowerMegaWatt, PowerGigaWatt, PowerTeraWatt, PowerBtuPerHour))

// Pressure is PressureConverter.
var Pressure = newConverter("PressureConverter", "pressure", kindBase, []ratio{
	r(PressureMillipascal, 1*1000),
	r(PressurePa, 1),
	r(PressureHpa, 1.0/100),
	r(PressureKpa, 1.0/1000),
	r(PressureBar, 1.0/100000),
	r(PressureCbar, 1.0/1000),
	r(PressureMbar, 1.0/100),
	r(PressureInhg, 1/(inToM*1000*standardGravity*mercuryDensity)),
	r(PressureInh2o, 1/inH2OToPa),
	r(PressurePsi, div(1, 6894.757)),
	r(PressureMmhg, 1/(mmToM*1000*standardGravity*mercuryDensity)),
	r(PressureAtm, 1.0/101325),
}, all(PressureMillipascal, PressurePa, PressureHpa, PressureKpa, PressureBar, PressureCbar, PressureMbar,
	PressureInhg, PressureInh2o, PressurePsi, PressureMmhg, PressureAtm))

// RadiationConcentration is RadiationConcentrationConverter.
var RadiationConcentration = newConverter("RadiationConcentrationConverter", "radiation_concentration", kindBase, []ratio{
	r(RadiationConcentrationBecquerelPerCubicMeter, 1),
	r(RadiationConcentrationPicocuriesPerLiter, 1/picocuriesPerLiterToBqPerM3),
}, all(RadiationConcentrationBecquerelPerCubicMeter, RadiationConcentrationPicocuriesPerLiter))

// ReactiveEnergy is ReactiveEnergyConverter.
var ReactiveEnergy = newConverter("ReactiveEnergyConverter", "reactive_energy", kindBase, []ratio{
	r(ReactiveEnergyVoltAmpereReactiveHour, 1),
	r(ReactiveEnergyKiloVoltAmpereReactiveHour, 1/1e3),
}, all(ReactiveEnergyVoltAmpereReactiveHour, ReactiveEnergyKiloVoltAmpereReactiveHour))

// ReactivePower is ReactivePowerConverter.
var ReactivePower = newConverter("ReactivePowerConverter", "reactive_power", kindBase, []ratio{
	r(ReactivePowerMillivoltAmpereReactive, 1*1000),
	r(ReactivePowerVoltAmpereReactive, 1),
	r(ReactivePowerKiloVoltAmpereReactive, 1.0/1000),
}, all(ReactivePowerMillivoltAmpereReactive, ReactivePowerVoltAmpereReactive, ReactivePowerKiloVoltAmpereReactive))

// Speed is SpeedConverter (with the Beaufort scale).
var Speed = newConverter("SpeedConverter", "speed", kindSpeed, []ratio{
	r(VolumetricFluxInchesPerDay, daysToSecs/inToM),
	r(VolumetricFluxInchesPerHour, hrsToSecs/inToM),
	r(VolumetricFluxMillimetersPerDay, daysToSecs/mmToM),
	r(VolumetricFluxMillimetersPerHour, hrsToSecs/mmToM),
	r(SpeedFeetPerSecond, 1/footToM),
	r(SpeedInchesPerSecond, 1/inToM),
	r(SpeedKilometersPerHour, hrsToSecs/kmToM),
	r(SpeedKnots, hrsToSecs/nauticalMileToM),
	r(SpeedMetersPerMinute, minToSec),
	r(SpeedMetersPerSecond, 1),
	r(SpeedMillimetersPerSecond, 1/mmToM),
	r(SpeedMilesPerHour, hrsToSecs/mileToM),
	r(SpeedBeaufort, 1),
}, all(VolumetricFluxInchesPerDay, VolumetricFluxInchesPerHour, VolumetricFluxMillimetersPerDay,
	VolumetricFluxMillimetersPerHour, SpeedInchesPerSecond, SpeedFeetPerSecond, SpeedKilometersPerHour,
	SpeedKnots, SpeedMetersPerMinute, SpeedMetersPerSecond, SpeedMilesPerHour, SpeedMillimetersPerSecond,
	SpeedBeaufort))

// SulphurDioxideConcentration is SulphurDioxideConcentrationConverter.
var SulphurDioxideConcentration = newConverter("SulphurDioxideConcentrationConverter", "sulphur_dioxide", kindBase, []ratio{
	r(RatioPartsPerBillion, 1e9),
	r(DensityMicrogramsPerCubicMeter, sulphurDioxideMolarMass/ambientIdealGasMolarVol*1e6),
}, all(RatioPartsPerBillion, DensityMicrogramsPerCubicMeter))

// Temperature is TemperatureConverter.
var Temperature = newConverter("TemperatureConverter", "temperature", kindTemperature, []ratio{
	r(TemperatureCelsius, 1.0),
	r(TemperatureFahrenheit, 1.8),
	r(TemperatureKelvin, 1.0),
}, all(TemperatureCelsius, TemperatureFahrenheit, TemperatureKelvin))

// TemperatureDelta is TemperatureDeltaConverter (temperature intervals).
var TemperatureDelta = newConverter("TemperatureDeltaConverter", "temperature_delta", kindBase, []ratio{
	r(TemperatureCelsius, 1.0),
	r(TemperatureFahrenheit, 1.8),
	r(TemperatureKelvin, 1.0),
}, all(TemperatureCelsius, TemperatureFahrenheit, TemperatureKelvin))

// UnitlessRatio is UnitlessRatioConverter; None (nil) is a valid unit.
var UnitlessRatio = newConverter("UnitlessRatioConverter", "unitless", kindBase, []ratio{
	{nil, 1},
	r(RatioPartsPerBillion, 1000000000),
	r(RatioPartsPerMillion, 1000000),
	r(RatioPercentage, 100),
}, []*string{nil, new(RatioPartsPerBillion), new(RatioPartsPerMillion), new(RatioPercentage)})

// Volume is VolumeConverter.
var Volume = newConverter("VolumeConverter", "volume", kindBase, []ratio{
	r(VolumeLiters, 1/lToCubicMeter),
	r(VolumeMilliliters, 1/mlToCubicMeter),
	r(VolumeGallons, 1/gallonToCubicMeter),
	r(VolumeFluidOunces, 1/fluidOunceToCubicMeter),
	r(VolumeCubicMeters, 1),
	r(VolumeCubicFeet, 1/cubicFootToCubicMeter),
	r(VolumeCentumCubicFeet, 1/(100*cubicFootToCubicMeter)),
	r(VolumeMilleCubicFeet, 1/(1000*cubicFootToCubicMeter)),
}, all(VolumeLiters, VolumeMilliliters, VolumeGallons, VolumeFluidOunces, VolumeCubicMeters, VolumeCubicFeet,
	VolumeCentumCubicFeet, VolumeMilleCubicFeet))

// VolumeFlowRate is VolumeFlowRateConverter.
var VolumeFlowRate = newConverter("VolumeFlowRateConverter", "volume_flow_rate", kindBase, []ratio{
	r(VolumeFlowRateCubicMetersPerHour, 1),
	r(VolumeFlowRateCubicMetersPerMinute, 1.0/hrsToMin),
	r(VolumeFlowRateCubicMetersPerSecond, 1.0/hrsToSecs),
	r(VolumeFlowRateCubicFeetPerMinute, 1/(hrsToMin*cubicFootToCubicMeter)),
	r(VolumeFlowRateLitersPerHour, 1/lToCubicMeter),
	r(VolumeFlowRateLitersPerMinute, 1/(hrsToMin*lToCubicMeter)),
	r(VolumeFlowRateLitersPerSecond, 1/(hrsToSecs*lToCubicMeter)),
	r(VolumeFlowRateGallonsPerHour, 1/gallonToCubicMeter),
	r(VolumeFlowRateGallonsPerMinute, 1/(hrsToMin*gallonToCubicMeter)),
	r(VolumeFlowRateGallonsPerDay, daysToHrs/gallonToCubicMeter),
	r(VolumeFlowRateMillilitersPerSecond, 1/(hrsToSecs*mlToCubicMeter)),
}, all(VolumeFlowRateCubicFeetPerMinute, VolumeFlowRateCubicMetersPerHour, VolumeFlowRateCubicMetersPerMinute,
	VolumeFlowRateCubicMetersPerSecond, VolumeFlowRateLitersPerHour, VolumeFlowRateLitersPerMinute,
	VolumeFlowRateLitersPerSecond, VolumeFlowRateGallonsPerHour, VolumeFlowRateGallonsPerMinute,
	VolumeFlowRateGallonsPerDay, VolumeFlowRateMillilitersPerSecond))

// Converters lists every converter.
var Converters = []*Converter{
	ApparentPower, Area, BloodGlucoseConcentration, CarbonMonoxideConcentration, Conductivity, DataRate,
	Distance, Duration, ElectricCurrent, Frequency, ElectricPotential, Energy, EnergyDistance, Information,
	Mass, MassVolumeConcentration, NitrogenDioxideConcentration, NitrogenMonoxideConcentration,
	OzoneConcentration, Power, Pressure, RadiationConcentration, ReactiveEnergy, ReactivePower, Speed,
	SulphurDioxideConcentration, Temperature, TemperatureDelta, UnitlessRatio, Volume, VolumeFlowRate,
}

// div divides at run time: a Go constant expression would divide exactly
// before rounding, while Python rounds the literal first.
func div(a, b float64) float64 { return a / b }
