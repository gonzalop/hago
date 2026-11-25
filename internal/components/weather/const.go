// Package weather implements Home Assistant's weather base entity platform
// (homeassistant/components/weather).
package weather

import (
	"github.com/gonzalop/hago/internal/units"
)

const (
	// Domain is the weather entity domain.
	Domain = "weather"

	// ServiceGetForecasts is the weather.get_forecasts entity service.
	ServiceGetForecasts = "get_forecasts"
)

// Forecast types supported by weather.get_forecasts and weather/subscribe_forecast.
const (
	ForecastDaily      = "daily"
	ForecastHourly     = "hourly"
	ForecastTwiceDaily = "twice_daily"
)

// WeatherEntityFeature flags (homeassistant/components/weather/const.py).
const (
	FeatureForecastDaily      int64 = 1
	FeatureForecastHourly     int64 = 2
	FeatureForecastTwiceDaily int64 = 4
)

// Condition constants.
const (
	ConditionClearNight     = "clear-night"
	ConditionCloudy         = "cloudy"
	ConditionExceptional    = "exceptional"
	ConditionFog            = "fog"
	ConditionHail           = "hail"
	ConditionLightning      = "lightning"
	ConditionLightningRainy = "lightning-rainy"
	ConditionPartlyCloudy   = "partlycloudy"
	ConditionPouring        = "pouring"
	ConditionRainy          = "rainy"
	ConditionSnowy          = "snowy"
	ConditionSnowyRainy     = "snowy-rainy"
	ConditionSunny          = "sunny"
	ConditionWindy          = "windy"
	ConditionWindyVariant   = "windy-variant"
)

// Weather state & capability attribute keys.
const (
	AttrHumidity            = "humidity"
	AttrOzone               = "ozone"
	AttrDewPoint            = "dew_point"
	AttrPressure            = "pressure"
	AttrPressureUnit        = "pressure_unit"
	AttrApparentTemperature = "apparent_temperature"
	AttrTemperature         = "temperature"
	AttrTemperatureUnit     = "temperature_unit"
	AttrVisibility          = "visibility"
	AttrVisibilityUnit      = "visibility_unit"
	AttrWindBearing         = "wind_bearing"
	AttrWindGustSpeed       = "wind_gust_speed"
	AttrWindSpeed           = "wind_speed"
	AttrWindSpeedUnit       = "wind_speed_unit"
	AttrPrecipitationUnit   = "precipitation_unit"
	AttrCloudCoverage       = "cloud_coverage"
	AttrUVIndex             = "uv_index"
)

// Forecast entry keys.
const (
	AttrForecastIsDaytime                = "is_daytime"
	AttrForecastCondition                = "condition"
	AttrForecastHumidity                 = "humidity"
	AttrForecastNativePrecipitation      = "native_precipitation"
	AttrForecastPrecipitation            = "precipitation"
	AttrForecastPrecipitationProbability = "precipitation_probability"
	AttrForecastNativePressure           = "native_pressure"
	AttrForecastPressure                 = "pressure"
	AttrForecastNativeApparentTemp       = "native_apparent_temperature"
	AttrForecastApparentTemp             = "apparent_temperature"
	AttrForecastNativeTemp               = "native_temperature"
	AttrForecastTemp                     = "temperature"
	AttrForecastNativeTempLow            = "native_templow"
	AttrForecastTempLow                  = "templow"
	AttrForecastTime                     = "datetime"
	AttrForecastWindBearing              = "wind_bearing"
	AttrForecastNativeWindGustSpeed      = "native_wind_gust_speed"
	AttrForecastWindGustSpeed            = "wind_gust_speed"
	AttrForecastNativeWindSpeed          = "native_wind_speed"
	AttrForecastWindSpeed                = "wind_speed"
	AttrForecastNativeDewPoint           = "native_dew_point"
	AttrForecastDewPoint                 = "dew_point"
	AttrForecastCloudCoverage            = "cloud_coverage"
	AttrForecastUVIndex                  = "uv_index"
)

// ValidUnits maps weather unit attribute names to their supported units.
var ValidUnits = map[string][]string{
	AttrPressureUnit: {
		units.PressureHpa,
		units.PressureKpa,
		units.PressureMbar,
		units.PressureInhg,
		units.PressureMmhg,
	},
	AttrTemperatureUnit: {
		units.TemperatureCelsius,
		units.TemperatureFahrenheit,
	},
	AttrPrecipitationUnit: {
		units.PrecipitationDepthMillimeters,
		units.PrecipitationDepthInches,
	},
	AttrVisibilityUnit: {
		units.LengthKilometers,
		units.LengthMiles,
	},
	AttrWindSpeedUnit: {
		units.SpeedBeaufort,
		units.SpeedFeetPerSecond,
		units.SpeedKilometersPerHour,
		units.SpeedKnots,
		units.SpeedMetersPerSecond,
		units.SpeedMilesPerHour,
	},
}

var forecastTypeToFlag = map[string]int64{
	ForecastDaily:      FeatureForecastDaily,
	ForecastHourly:     FeatureForecastHourly,
	ForecastTwiceDaily: FeatureForecastTwiceDaily,
}

// Forecast represents one forecast period in native units.
type Forecast struct {
	Datetime                 string
	IsDaytime                *bool
	Condition                *string
	Humidity                 *float64
	NativePrecipitation      *float64
	PrecipitationProbability *int64
	NativePressure           *float64
	NativeApparentTemp       *float64
	NativeTemp               *float64
	NativeTempLow            *float64
	WindBearing              any // float64 degrees or string compass direction
	NativeWindGustSpeed      *float64
	NativeWindSpeed          *float64
	NativeDewPoint           *float64
	CloudCoverage            *float64
	UVIndex                  *float64
}
