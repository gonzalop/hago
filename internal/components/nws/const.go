// Package nws implements Home Assistant's National Weather Service (NWS)
// integration against api.weather.gov.
package nws

import (
	"time"

	"github.com/gonzalop/hago/internal/components/weather"
)

const (
	// Domain is the NWS integration domain.
	Domain = "nws"

	// ServiceGetForecastsExtra is the nws.get_forecasts_extra entity service.
	ServiceGetForecastsExtra = "get_forecasts_extra"

	// Attribution is the required NOAA/NWS attribution string.
	Attribution = "Data from National Weather Service/NOAA"
)

// Config entry keys matching HA's nws/const.py and config_flow.py.
const (
	ConfAPIKey         = "api_key"
	ConfLocation       = "location"
	ConfLatitude       = "latitude"
	ConfLongitude      = "longitude"
	ConfLocationEntity = "location_entity"
	ConfStation        = "station"
)

// Forecast extra attribute keys returned by nws.get_forecasts_extra.
const (
	AttrForecastShortDescription    = "short_description"
	AttrForecastDetailedDescription = "detailed_description"
)

const (
	modeDayNight = "daynight"
	modeHourly   = "hourly"

	defaultScanInterval     = 10 * time.Minute
	observationValidTime    = 60 * time.Minute
	forecastValidTime       = 45 * time.Minute
	updateTimePeriod        = 240 * time.Minute
	locationChangeThreshold = 2000.0 // meters

	defaultBaseURL = "https://api.weather.gov"
)

type conditionRule struct {
	haCondition string
	nwsNames    []string
}

// conditionRules preserves HA's priority order from nws/const.py CONDITION_CLASSES.
var conditionRules = []conditionRule{
	{weather.ConditionExceptional, []string{
		"Tornado", "Hurricane conditions", "Tropical storm conditions",
		"Dust", "Smoke", "Haze", "Hot", "Cold",
	}},
	{weather.ConditionSnowy, []string{"Snow", "Sleet", "Snow/sleet", "Blizzard"}},
	{weather.ConditionSnowyRainy, []string{
		"Rain/snow", "Rain/sleet", "Freezing rain/snow", "Freezing rain", "Rain/freezing rain",
	}},
	{weather.ConditionLightningRainy, []string{
		"Thunderstorm (high cloud cover)",
		"Thunderstorm (medium cloud cover)",
		"Thunderstorm (low cloud cover)",
	}},
	{weather.ConditionRainy, []string{
		"Rain",
		"Rain showers (high cloud cover)",
		"Rain showers (low cloud cover)",
	}},
	{weather.ConditionWindyVariant, []string{"Mostly cloudy and windy", "Overcast and windy"}},
	{weather.ConditionWindy, []string{
		"Fair/clear and windy", "A few clouds and windy", "Partly cloudy and windy",
	}},
	{weather.ConditionFog, []string{"Fog/mist"}},
	{"clear", []string{"Fair/clear"}},
	{weather.ConditionCloudy, []string{"Mostly cloudy", "Overcast"}},
	{weather.ConditionPartlyCloudy, []string{"A few clouds", "Partly cloudy"}},
}

// iconCodeToText maps api.weather.gov icon codes to pynws weather descriptions.
var iconCodeToText = map[string]string{
	"skc":             "Fair/clear",
	"few":             "A few clouds",
	"sct":             "Partly cloudy",
	"bkn":             "Mostly cloudy",
	"ovc":             "Overcast",
	"wind_skc":        "Fair/clear and windy",
	"wind_few":        "A few clouds and windy",
	"wind_sct":        "Partly cloudy and windy",
	"wind_bkn":        "Mostly cloudy and windy",
	"wind_ovc":        "Overcast and windy",
	"snow":            "Snow",
	"rain_snow":       "Rain/snow",
	"rain_sleet":      "Rain/sleet",
	"snow_sleet":      "Snow/sleet",
	"fzra":            "Freezing rain",
	"rain_fzra":       "Rain/freezing rain",
	"snow_fzra":       "Freezing rain/snow",
	"sleet":           "Sleet",
	"rain":            "Rain",
	"rain_showers":    "Rain showers (high cloud cover)",
	"rain_showers_hi": "Rain showers (low cloud cover)",
	"tsra":            "Thunderstorm (high cloud cover)",
	"tsra_sct":        "Thunderstorm (medium cloud cover)",
	"tsra_hi":         "Thunderstorm (low cloud cover)",
	"tornado":         "Tornado",
	"hurricane":       "Hurricane conditions",
	"tropical_storm":  "Tropical storm conditions",
	"dust":            "Dust",
	"smoke":           "Smoke",
	"haze":            "Haze",
	"hot":             "Hot",
	"cold":            "Cold",
	"blizzard":        "Blizzard",
	"fog":             "Fog/mist",
}

// compassToDegrees maps 16-point compass directions from NWS forecasts to degrees.
var compassToDegrees = map[string]float64{
	"N":   0,
	"NNE": 22.5,
	"NE":  45,
	"ENE": 67.5,
	"E":   90,
	"ESE": 112.5,
	"SE":  135,
	"SSE": 157.5,
	"S":   180,
	"SSW": 202.5,
	"SW":  225,
	"WSW": 247.5,
	"W":   270,
	"WNW": 292.5,
	"NW":  315,
	"NNW": 337.5,
}
