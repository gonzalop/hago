// Package generichygrostat implements Home Assistant's generic_hygrostat
// humidifier platform and helper integration.
package generichygrostat

// Domain is the Home Assistant domain for Generic Hygrostat.
const Domain = "generic_hygrostat"

// Configuration keys, defaults, and state attribute names for generic_hygrostat.
const (
	ConfHumidifier     = "humidifier"
	ConfSensor         = "target_sensor"
	ConfDeviceClass    = "device_class"
	ConfMinHumidity    = "min_humidity"
	ConfMaxHumidity    = "max_humidity"
	ConfTargetHumidity = "target_humidity"
	ConfMinDur         = "min_cycle_duration"
	ConfDryTolerance   = "dry_tolerance"
	ConfWetTolerance   = "wet_tolerance"
	ConfKeepAlive      = "keep_alive"
	ConfInitialState   = "initial_state"
	ConfAwayHumidity   = "away_humidity"
	ConfAwayFixed      = "away_fixed"
	ConfStaleDuration  = "sensor_stale_duration"
	ConfName           = "name"
	ConfUniqueID       = "unique_id"

	DefaultTolerance = 3.0
	DefaultName      = "Generic Hygrostat"

	AttrSavedHumidity = "saved_humidity"
)
