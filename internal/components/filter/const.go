// Package filter implements Home Assistant's filter sensor helper.
package filter

// Domain is the Home Assistant integration domain for Filter sensors.
const Domain = "filter"

// Filter algorithm names.
const (
	FilterNameRange        = "range"
	FilterNameLowpass      = "lowpass"
	FilterNameOutlier      = "outlier"
	FilterNameThrottle     = "throttle"
	FilterNameTimeThrottle = "time_throttle"
	FilterNameTimeSMA      = "time_simple_moving_average"
)

// Configuration keys.
const (
	ConfEntityID           = "entity_id"
	ConfName               = "name"
	ConfUniqueID           = "unique_id"
	ConfFilters            = "filters"
	ConfFilterName         = "filter"
	ConfFilterWindowSize   = "window_size"
	ConfFilterPrecision    = "precision"
	ConfFilterRadius       = "radius"
	ConfFilterTimeConstant = "time_constant"
	ConfFilterLowerBound   = "lower_bound"
	ConfFilterUpperBound   = "upper_bound"
	ConfTimeSMAType        = "type"
	TimeSMALast            = "last"
)

// Default values.
const (
	Icon                      = "mdi:chart-line-variant"
	DefaultName               = "Filtered sensor"
	DefaultWindowSize         = 1
	DefaultPrecision          = 2
	DefaultFilterRadius       = 2.0
	DefaultFilterTimeConstant = 10
)

// State attribute keys.
const (
	AttrEntityID = "entity_id"
)

var filterNames = []string{
	FilterNameLowpass,
	FilterNameOutlier,
	FilterNameRange,
	FilterNameThrottle,
	FilterNameTimeSMA,
	FilterNameTimeThrottle,
}
