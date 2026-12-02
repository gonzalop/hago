// Package derivative implements Home Assistant's Derivative sensor helper
// (homeassistant/components/derivative).
package derivative

import (
	"math/big"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/units"
)

// Domain is the derivative helper domain.
const Domain = "derivative"

// Configuration and attribute keys.
const (
	ConfName           = "name"
	ConfUniqueID       = "unique_id"
	ConfSource         = "source"
	ConfRoundDigits    = "round"
	ConfTimeWindow     = "time_window"
	ConfUnit           = "unit"
	ConfUnitPrefix     = "unit_prefix"
	ConfUnitTime       = "unit_time"
	ConfMaxSubInterval = "max_sub_interval"

	AttrSource    = "source"
	ServiceReload = "reload"

	DefaultRound = 3
)

// UnitPrefixes maps SI prefixes to exact rational scale factors.
var UnitPrefixes = map[string]*big.Rat{
	"":  big.NewRat(1, 1),
	"n": big.NewRat(1, 1_000_000_000),
	"μ": big.NewRat(1, 1_000_000),
	"m": big.NewRat(1, 1_000),
	"k": big.NewRat(1_000, 1),
	"M": big.NewRat(1_000_000, 1),
	"G": big.NewRat(1_000_000_000, 1),
	"T": big.NewRat(1_000_000_000_000, 1),
	"P": big.NewRat(1_000_000_000_000_000, 1),
}

// UnitTime maps time units to seconds.
var UnitTime = map[string]int64{
	units.TimeSeconds: 1,
	units.TimeMinutes: 60,
	units.TimeHours:   3600,
	units.TimeDays:    86400,
}

// DerivedClass maps source sensor device classes to derived device classes.
var DerivedClass = map[string]string{
	sensor.DeviceClassEnergy:        sensor.DeviceClassPower,
	sensor.DeviceClassEnergyStorage: sensor.DeviceClassPower,
	sensor.DeviceClassDataSize:      sensor.DeviceClassDataRate,
	sensor.DeviceClassDistance:      sensor.DeviceClassSpeed,
	sensor.DeviceClassWater:         sensor.DeviceClassVolumeFlowRate,
	sensor.DeviceClassGas:           sensor.DeviceClassVolumeFlowRate,
	sensor.DeviceClassVolume:        sensor.DeviceClassVolumeFlowRate,
	sensor.DeviceClassVolumeStorage: sensor.DeviceClassVolumeFlowRate,
}
