// Package trend implements Home Assistant's trend binary_sensor helper.
package trend

// Domain is the Home Assistant integration domain for Trend binary sensors.
const Domain = "trend"

// Configuration keys.
const (
	ConfAttribute      = "attribute"
	ConfDeviceClass    = "device_class"
	ConfEntityID       = "entity_id"
	ConfFriendlyName   = "friendly_name"
	ConfInvert         = "invert"
	ConfMaxSamples     = "max_samples"
	ConfMinGradient    = "min_gradient"
	ConfMinSamples     = "min_samples"
	ConfName           = "name"
	ConfSampleDuration = "sample_duration"
	ConfSensors        = "sensors"
	ConfUniqueID       = "unique_id"
)

// Default values.
const (
	DefaultMaxSamples     = 2
	DefaultMinSamples     = 2
	DefaultMinGradient    = 0.0
	DefaultSampleDuration = 0
)

// State attribute keys.
const (
	AttrEntityID       = "entity_id"
	AttrGradient       = "gradient"
	AttrInvert         = "invert"
	AttrMinGradient    = "min_gradient"
	AttrSampleCount    = "sample_count"
	AttrSampleDuration = "sample_duration"
)
