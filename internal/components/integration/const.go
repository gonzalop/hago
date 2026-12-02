// Package integration implements Home Assistant's Riemann sum integral
// helper (homeassistant/components/integration).
package integration

import "github.com/gonzalop/hago/internal/units"

// Domain is the integration helper domain.
const Domain = "integration"

// Configuration keys.
const (
	ConfMethod            = "method"
	ConfName              = "name"
	ConfUniqueID          = "unique_id"
	ConfDeviceClass       = "device_class"
	ConfRoundDigits       = "round"
	ConfSourceSensor      = "source"
	ConfUnitOfMeasurement = "unit"
	ConfUnitPrefix        = "unit_prefix"
	ConfUnitTime          = "unit_time"
	ConfMaxSubInterval    = "max_sub_interval"
)

// Integration methods.
const (
	MethodTrapezoidal = "trapezoidal"
	MethodLeft        = "left"
	MethodRight       = "right"
)

// IntegrationMethods lists the supported Riemann sum methods.
var IntegrationMethods = []string{MethodTrapezoidal, MethodLeft, MethodRight}

// DefaultRound is the default rounding precision for YAML configs.
const DefaultRound = 3

// DefaultIcon is the fallback icon when no device class is derived.
const DefaultIcon = "mdi:chart-histogram"

// AttrSource is the state attribute naming the source entity.
const AttrSource = "source"

// UnitPrefixes maps SI prefix strings to their scale factor.
var UnitPrefixes = map[string]int64{
	"":  1,
	"k": 1_000,
	"M": 1_000_000,
	"G": 1_000_000_000,
	"T": 1_000_000_000_000,
}

// UnitTime maps time unit strings to seconds.
var UnitTime = map[string]int64{
	units.TimeSeconds: 1,
	units.TimeMinutes: 60,
	units.TimeHours:   3600,
	units.TimeDays:    86400,
}
