package number

import (
	"slices"
	"strings"
)

// ConvertibleUnits returns the sorted list of supported units for a convertible
// number device class (number/websocket_api.py's ws_device_class_units).
func ConvertibleUnits(deviceClass string) []string {
	if UnitConverters[deviceClass] == nil {
		return nil
	}
	raw, ok := DeviceClassUnits[deviceClass]
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, u := range raw {
		if u != nil {
			out = append(out, *u)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	return out
}
