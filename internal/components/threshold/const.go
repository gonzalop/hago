// Package threshold implements Home Assistant's threshold binary_sensor helper.
package threshold

// Domain is the Home Assistant integration domain for Threshold binary sensors.
const Domain = "threshold"

// Configuration keys.
const (
	ConfDeviceClass = "device_class"
	ConfEntityID    = "entity_id"
	ConfHysteresis  = "hysteresis"
	ConfLower       = "lower"
	ConfName        = "name"
	ConfUpper       = "upper"
)

// Default values.
const (
	DefaultHysteresis = 0.0
	DefaultName       = "Threshold"
)

// Position values.
const (
	PositionAbove   = "above"
	PositionBelow   = "below"
	PositionInRange = "in_range"
	PositionUnknown = "unknown"
)

// Threshold types.
const (
	TypeLower = "lower"
	TypeRange = "range"
	TypeUpper = "upper"
)

// State attribute keys.
const (
	AttrEntityID    = "entity_id"
	AttrHysteresis  = "hysteresis"
	AttrLower       = "lower"
	AttrPosition    = "position"
	AttrSensorValue = "sensor_value"
	AttrType        = "type"
	AttrUpper       = "upper"
)
