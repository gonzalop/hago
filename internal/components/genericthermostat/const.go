// Package genericthermostat implements Home Assistant's generic_thermostat
// climate platform and helper integration.
package genericthermostat

import "github.com/gonzalop/hago/internal/components/climate"

// Domain is the Home Assistant domain for Generic Thermostat.
const Domain = "generic_thermostat"

// Configuration keys, defaults, and HVAC action values for generic_thermostat.
const (
	ConfACMode          = "ac_mode"
	ConfColdTolerance   = "cold_tolerance"
	ConfDurCooldown     = "cycle_cooldown"
	ConfHeater          = "heater"
	ConfHotTolerance    = "hot_tolerance"
	ConfInitialHVACMode = "initial_hvac_mode"
	ConfKeepAlive       = "keep_alive"
	ConfMaxDur          = "max_cycle_duration"
	ConfMaxTemp         = "max_temp"
	ConfMinDur          = "min_cycle_duration"
	ConfMinTemp         = "min_temp"
	ConfName            = "name"
	ConfPrecision       = "precision"
	ConfSensor          = "target_sensor"
	ConfTargetTemp      = "target_temp"
	ConfTempStep        = "target_temp_step"
	ConfUniqueID        = "unique_id"

	DefaultName      = "Generic Thermostat"
	DefaultTolerance = 0.3

	HVACActionOff     = "off"
	HVACActionIdle    = "idle"
	HVACActionHeating = "heating"
	HVACActionCooling = "cooling"
)

// PresetSpec pairs a climate preset mode name with its YAML/options key.
type PresetSpec struct {
	Mode string
	Key  string
}

// Presets is the ordered list of generic_thermostat presets matching HA's CONF_PRESETS.
var Presets = []PresetSpec{
	{Mode: "away", Key: "away_temp"},
	{Mode: "comfort", Key: "comfort_temp"},
	{Mode: "eco", Key: "eco_temp"},
	{Mode: "home", Key: "home_temp"},
	{Mode: "sleep", Key: "sleep_temp"},
	{Mode: "activity", Key: "activity_temp"},
}

var validInitialHVACModes = []any{
	climate.HVACCool,
	climate.HVACHeat,
	climate.HVACOff,
}

var validPrecisions = []any{
	climate.PrecisionTenths,
	climate.PrecisionHalves,
	climate.PrecisionWhole,
}
