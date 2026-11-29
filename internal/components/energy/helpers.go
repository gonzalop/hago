package energy

import (
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// directionSensors is _direction_sensors: the battery direction power
// sensors in a fixed order.
func directionSensors(pc *pyval.Dict) []string {
	var out []string
	for _, d := range batteryDirections {
		if s, ok := pc.StrOK(d.power); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// powerSensorUniqueID is generate_power_sensor_unique_id.
func powerSensorUniqueID(sourceType string, pc *pyval.Dict) string {
	if s, ok := pc.GetStr("stat_rate_inverted"); ok {
		return "energy_power_" + sourceType + "_inverted_" + strings.ReplaceAll(pyval.Str(s), ".", "_")
	}
	from, okf := pc.GetStr("stat_rate_from")
	to, okt := pc.GetStr("stat_rate_to")
	if okf && okt {
		return "energy_power_" + sourceType + "_combined_" + strings.ReplaceAll(pyval.Str(from), ".", "_") + "_" +
			strings.ReplaceAll(pyval.Str(to), ".", "_")
	}
	var dirs []string
	for _, d := range batteryDirections {
		if s, ok := pc.StrOK(d.power); ok && s != "" {
			dirs = append(dirs, strings.TrimPrefix(d.power, "stat_rate_")+"="+s)
		}
	}
	// Schema validation ensures one of the methods above is used.
	return "energy_power_" + sourceType + "_directions_" + strings.Join(dirs, ",")
}

// powerSensorEntityID is generate_power_sensor_entity_id.
func powerSensorEntityID(sourceType string, pc *pyval.Dict) string {
	if v, ok := pc.GetStr("stat_rate_inverted"); ok {
		s := pyval.Str(v)
		if strings.HasPrefix(s, "sensor.") {
			return s + "_inverted"
		}
		return "sensor." + strings.ReplaceAll(s, ".", "_") + "_inverted"
	}
	from, okf := pc.GetStr("stat_rate_from")
	to, okt := pc.GetStr("stat_rate_to")
	if okf && okt {
		return "sensor.energy_" + sourceType + "_" + strings.TrimPrefix(pyval.Str(from), "sensor.") + "_" +
			strings.TrimPrefix(pyval.Str(to), "sensor.") + "_net_power"
	}
	ids := directionSensors(pc)
	for i, s := range ids {
		ids[i] = strings.TrimPrefix(s, "sensor.")
	}
	return "sensor.energy_" + sourceType + "_" + strings.Join(ids, "_") + "_net_power"
}
