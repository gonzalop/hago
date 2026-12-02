// Package utilitymeter implements Home Assistant's Utility Meter integration
// (homeassistant/components/utility_meter).
package utilitymeter

// Domain is the utility_meter integration domain.
const Domain = "utility_meter"

// Cycle / meter types.
const (
	QuarterHourly = "quarter-hourly"
	Hourly        = "hourly"
	Daily         = "daily"
	Weekly        = "weekly"
	Monthly       = "monthly"
	Bimonthly     = "bimonthly"
	Quarterly     = "quarterly"
	Yearly        = "yearly"
)

// MeterTypes lists all supported named reset cycles.
var MeterTypes = []string{
	QuarterHourly,
	Hourly,
	Daily,
	Weekly,
	Monthly,
	Bimonthly,
	Quarterly,
	Yearly,
}

// Configuration keys.
const (
	ConfMeter                      = "meter"
	ConfName                       = "name"
	ConfUniqueID                   = "unique_id"
	ConfSourceSensor               = "source"
	ConfMeterType                  = "cycle"
	ConfMeterOffset                = "offset"
	ConfMeterDeltaValues           = "delta_values"
	ConfMeterNetConsumption        = "net_consumption"
	ConfMeterPeriodicallyResetting = "periodically_resetting"
	ConfTariffs                    = "tariffs"
	ConfTariff                     = "tariff"
	ConfCronPattern                = "cron"
	ConfSensorAlwaysAvailable      = "always_available"

	MaxMeterOffsetDays = 27
)

// State attribute names and status values.
const (
	AttrLastPeriod     = "last_period"
	AttrLastReset      = "last_reset"
	AttrLastValidState = "last_valid_state"
	AttrNextReset      = "next_reset"
	AttrStatus         = "status"
	AttrTariff         = "tariff"

	StatusPaused     = "paused"
	StatusCollecting = "collecting"
)

// Service names and arguments.
const (
	ServiceCalibrate = "calibrate"
	ServiceReset     = "reset"
	ArgValue         = "value"
)
