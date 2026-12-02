// Package tod implements Home Assistant's Times of the Day (tod) binary_sensor helper.
package tod

// Domain is the Home Assistant integration domain for Times of the Day binary sensors.
const Domain = "tod"

// Configuration keys.
const (
	ConfAfter        = "after"
	ConfAfterOffset  = "after_offset"
	ConfAfterTime    = "after_time"
	ConfBefore       = "before"
	ConfBeforeOffset = "before_offset"
	ConfBeforeTime   = "before_time"
	ConfName         = "name"
	ConfUniqueID     = "unique_id"
)

// State attribute keys.
const (
	AttrAfter      = "after"
	AttrBefore     = "before"
	AttrNextUpdate = "next_update"
)
