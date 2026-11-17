package units

// Units of measurement (homeassistant/const.py UnitOf* enums and the plain
// unit constants used by sensor and number).

// Plain unit constants.
const (
	Degree                          = "°"
	LightLux                        = "lx"
	Percentage                      = "%"
	RevolutionsPerMinute            = "rpm"
	SignalStrengthDecibels          = "dB"
	SignalStrengthDecibelsMilliwatt = "dBm"
)

// UnitNotRecognizedTemplate is UNIT_NOT_RECOGNIZED_TEMPLATE.
const UnitNotRecognizedTemplate = "{} is not a recognized {} unit."

// Unit types of a unit system (LENGTH, AREA, ...).
const (
	TypeLength                   = "length"
	TypeAccumulatedPrecipitation = "accumulated_precipitation"
	TypeArea                     = "area"
	TypeMass                     = "mass"
	TypePressure                 = "pressure"
	TypeTemperature              = "temperature"
	TypeVolume                   = "volume"
	TypeWindSpeed                = "wind_speed"
)

// UnitOfApparentPower.
const (
	ApparentPowerMillivoltAmpere = "mVA"
	ApparentPowerVoltAmpere      = "VA"
	ApparentPowerKiloVoltAmpere  = "kVA"
)

// UnitOfArea.
const (
	AreaSquareMeters      = "m²"
	AreaSquareCentimeters = "cm²"
	AreaSquareKilometers  = "km²"
	AreaSquareMillimeters = "mm²"
	AreaSquareInches      = "in²"
	AreaSquareFeet        = "ft²"
	AreaSquareYards       = "yd²"
	AreaSquareMiles       = "mi²"
	AreaAcres             = "ac"
	AreaHectares          = "ha"
)

// UnitOfBloodGlucoseConcentration.
const (
	BloodGlucoseConcentrationMilligramsPerDeciliter = "mg/dL"
	BloodGlucoseConcentrationMillimolePerLiter      = "mmol/L"
)

// UnitOfConductivity.
const (
	ConductivitySiemensPerCm      = "S/cm"
	ConductivityMicrosiemensPerCm = "μS/cm"
	ConductivityMillisiemensPerCm = "mS/cm"
)

// UnitOfDataRate.
const (
	DataRateBitsPerSecond      = "bit/s"
	DataRateKilobitsPerSecond  = "kbit/s"
	DataRateMegabitsPerSecond  = "Mbit/s"
	DataRateGigabitsPerSecond  = "Gbit/s"
	DataRateBytesPerSecond     = "B/s"
	DataRateKilobytesPerSecond = "kB/s"
	DataRateMegabytesPerSecond = "MB/s"
	DataRateGigabytesPerSecond = "GB/s"
	DataRateKibibytesPerSecond = "KiB/s"
	DataRateMebibytesPerSecond = "MiB/s"
	DataRateGibibytesPerSecond = "GiB/s"
)

// UnitOfDensity.
const (
	DensityGramsPerCubicMeter      = "g/m³"
	DensityMilligramsPerCubicMeter = "mg/m³"
	DensityMicrogramsPerCubicMeter = "μg/m³"
	DensityMicrogramsPerCubicFoot  = "μg/ft³"
)

// UnitOfElectricCurrent.
const (
	ElectricCurrentMicroampere = "μA"
	ElectricCurrentMilliampere = "mA"
	ElectricCurrentAmpere      = "A"
)

// UnitOfElectricPotential.
const (
	ElectricPotentialMicrovolt = "μV"
	ElectricPotentialMillivolt = "mV"
	ElectricPotentialVolt      = "V"
	ElectricPotentialKilovolt  = "kV"
	ElectricPotentialMegavolt  = "MV"
)

// UnitOfEnergy.
const (
	EnergyJoule         = "J"
	EnergyKiloJoule     = "kJ"
	EnergyMegaJoule     = "MJ"
	EnergyGigaJoule     = "GJ"
	EnergyMilliwattHour = "mWh"
	EnergyWattHour      = "Wh"
	EnergyKiloWattHour  = "kWh"
	EnergyMegaWattHour  = "MWh"
	EnergyGigaWattHour  = "GWh"
	EnergyTeraWattHour  = "TWh"
	EnergyCalorie       = "cal"
	EnergyKiloCalorie   = "kcal"
	EnergyMegaCalorie   = "Mcal"
	EnergyGigaCalorie   = "Gcal"
	EnergyTherm         = "thm"
)

// UnitOfEnergyDistance.
const (
	EnergyDistanceKiloWattHourPer100Km = "kWh/100km"
	EnergyDistanceWattHourPerKm        = "Wh/km"
	EnergyDistanceMilesPerKiloWattHour = "mi/kWh"
	EnergyDistanceKmPerKiloWattHour    = "km/kWh"
)

// UnitOfFrequency.
const (
	FrequencyMillihertz = "mHz"
	FrequencyHertz      = "Hz"
	FrequencyKilohertz  = "kHz"
	FrequencyMegahertz  = "MHz"
	FrequencyGigahertz  = "GHz"
)

// UnitOfInformation.
const (
	InformationBits       = "bit"
	InformationKilobits   = "kbit"
	InformationMegabits   = "Mbit"
	InformationGigabits   = "Gbit"
	InformationBytes      = "B"
	InformationKilobytes  = "kB"
	InformationMegabytes  = "MB"
	InformationGigabytes  = "GB"
	InformationTerabytes  = "TB"
	InformationPetabytes  = "PB"
	InformationExabytes   = "EB"
	InformationZettabytes = "ZB"
	InformationYottabytes = "YB"
	InformationKibibytes  = "KiB"
	InformationMebibytes  = "MiB"
	InformationGibibytes  = "GiB"
	InformationTebibytes  = "TiB"
	InformationPebibytes  = "PiB"
	InformationExbibytes  = "EiB"
	InformationZebibytes  = "ZiB"
	InformationYobibytes  = "YiB"
)

// UnitOfIrradiance.
const (
	IrradianceWattsPerSquareMeter   = "W/m²"
	IrradianceBtusPerHourSquareFoot = "BTU/(h⋅ft²)"
)

// UnitOfLength.
const (
	LengthMillimeters   = "mm"
	LengthCentimeters   = "cm"
	LengthMeters        = "m"
	LengthKilometers    = "km"
	LengthInches        = "in"
	LengthFeet          = "ft"
	LengthYards         = "yd"
	LengthMiles         = "mi"
	LengthNauticalMiles = "nmi"
)

// UnitOfMass.
const (
	MassGrams      = "g"
	MassKilograms  = "kg"
	MassMilligrams = "mg"
	MassMicrograms = "μg"
	MassOunces     = "oz"
	MassPounds     = "lb"
	MassStones     = "st"
)

// UnitOfPower.
const (
	PowerMilliwatt  = "mW"
	PowerWatt       = "W"
	PowerKiloWatt   = "kW"
	PowerMegaWatt   = "MW"
	PowerGigaWatt   = "GW"
	PowerTeraWatt   = "TW"
	PowerBtuPerHour = "BTU/h"
)

// UnitOfPrecipitationDepth.
const (
	PrecipitationDepthInches      = "in"
	PrecipitationDepthMillimeters = "mm"
	PrecipitationDepthCentimeters = "cm"
)

// UnitOfPressure.
const (
	PressureMillipascal = "mPa"
	PressurePa          = "Pa"
	PressureHpa         = "hPa"
	PressureKpa         = "kPa"
	PressureBar         = "bar"
	PressureCbar        = "cbar"
	PressureMbar        = "mbar"
	PressureMmhg        = "mmHg"
	PressureInhg        = "inHg"
	PressureInh2o       = "inH₂O"
	PressurePsi         = "psi"
	PressureAtm         = "atm"
)

// UnitOfRadiationConcentration.
const (
	RadiationConcentrationBecquerelPerCubicMeter = "Bq/m³"
	RadiationConcentrationPicocuriesPerLiter     = "pCi/L"
)

// UnitOfRatio.
const (
	RatioPartsPerMillion = "ppm"
	RatioPartsPerBillion = "ppb"
	RatioPercentage      = "%"
)

// UnitOfReactiveEnergy.
const (
	ReactiveEnergyVoltAmpereReactiveHour     = "varh"
	ReactiveEnergyKiloVoltAmpereReactiveHour = "kvarh"
)

// UnitOfReactivePower.
const (
	ReactivePowerMillivoltAmpereReactive = "mvar"
	ReactivePowerVoltAmpereReactive      = "var"
	ReactivePowerKiloVoltAmpereReactive  = "kvar"
)

// UnitOfSoundPressure.
const (
	SoundPressureDecibel          = "dB"
	SoundPressureWeightedDecibelA = "dBA"
)

// UnitOfSpeed.
const (
	SpeedBeaufort             = "Beaufort"
	SpeedFeetPerSecond        = "ft/s"
	SpeedInchesPerSecond      = "in/s"
	SpeedMetersPerMinute      = "m/min"
	SpeedMetersPerSecond      = "m/s"
	SpeedKilometersPerHour    = "km/h"
	SpeedKnots                = "kn"
	SpeedMilesPerHour         = "mph"
	SpeedMillimetersPerSecond = "mm/s"
)

// UnitOfTemperature.
const (
	TemperatureCelsius    = "°C"
	TemperatureFahrenheit = "°F"
	TemperatureKelvin     = "K"
)

// UnitOfTime.
const (
	TimeMicroseconds = "μs"
	TimeMilliseconds = "ms"
	TimeSeconds      = "s"
	TimeMinutes      = "min"
	TimeHours        = "h"
	TimeDays         = "d"
	TimeWeeks        = "w"
	TimeMonths       = "m"
	TimeYears        = "y"
)

// UnitOfVolume.
const (
	VolumeCubicFeet       = "ft³"
	VolumeCentumCubicFeet = "CCF"
	VolumeMilleCubicFeet  = "MCF"
	VolumeCubicMeters     = "m³"
	VolumeLiters          = "L"
	VolumeMilliliters     = "mL"
	VolumeGallons         = "gal"
	VolumeFluidOunces     = "fl. oz."
)

// UnitOfVolumeFlowRate.
const (
	VolumeFlowRateCubicMetersPerHour   = "m³/h"
	VolumeFlowRateCubicMetersPerMinute = "m³/min"
	VolumeFlowRateCubicMetersPerSecond = "m³/s"
	VolumeFlowRateCubicFeetPerMinute   = "ft³/min"
	VolumeFlowRateLitersPerHour        = "L/h"
	VolumeFlowRateLitersPerMinute      = "L/min"
	VolumeFlowRateLitersPerSecond      = "L/s"
	VolumeFlowRateGallonsPerHour       = "gal/h"
	VolumeFlowRateGallonsPerMinute     = "gal/min"
	VolumeFlowRateGallonsPerDay        = "gal/d"
	VolumeFlowRateMillilitersPerSecond = "mL/s"
)

// UnitOfVolumetricFlux.
const (
	VolumetricFluxInchesPerDay       = "in/d"
	VolumetricFluxInchesPerHour      = "in/h"
	VolumetricFluxMillimetersPerDay  = "mm/d"
	VolumetricFluxMillimetersPerHour = "mm/h"
)
