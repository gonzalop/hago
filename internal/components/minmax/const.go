// Package minmax implements Home Assistant's min_max sensor helper.
package minmax

// Domain is the Home Assistant integration domain for Min/Max sensors.
const Domain = "min_max"

// Configuration keys.
const (
	ConfEntityIDs   = "entity_ids"
	ConfName        = "name"
	ConfRoundDigits = "round_digits"
	ConfType        = "type"
	ConfUniqueID    = "unique_id"
)

// Sensor types.
const (
	TypeMin    = "min"
	TypeMax    = "max"
	TypeMean   = "mean"
	TypeMedian = "median"
	TypeLast   = "last"
	TypeRange  = "range"
	TypeSum    = "sum"
)

// State attribute keys.
const (
	AttrEntityID     = "entity_id"
	AttrLastEntityID = "last_entity_id"
	AttrMaxEntityID  = "max_entity_id"
	AttrMinEntityID  = "min_entity_id"
)

// Default values.
const (
	Icon               = "mdi:calculator"
	DefaultRoundDigits = 2
	DefaultType        = TypeMax
)

var sensorTypes = []string{
	TypeMin,
	TypeMax,
	TypeMean,
	TypeMedian,
	TypeLast,
	TypeRange,
	TypeSum,
}
