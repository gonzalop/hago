// Package sensor is the sensor domain (homeassistant/components/sensor):
// entities reporting a value, with device-class validation and unit
// conversion driven by the entity registry options.
package sensor

import (
	"strings"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// Setup creates the sensor component (async_setup). Sensors register no
// services.
func Setup(m *entity.Manager) *entity.Component {
	return m.NewComponent(Domain, ScanInterval)
}

// UpdateSuggestedUnits makes every sensor recompute its suggested unit,
// after the unit system changed (async_update_suggested_units).
func UpdateSuggestedUnits(er *registry.EntityRegistry) {
	for _, e := range er.List() {
		if e.Domain() != Domain {
			continue
		}
		opts := pyval.NewDict()
		if po := optionDict(e, privateKey); po != nil {
			opts = po.Copy()
		}
		_ = opts.Set(refreshKey, true)
		_, _ = er.UpdateEntityOptions(e.EntityID, privateKey, opts)
	}
}

// displayPrecision is _display_precision.
func displayPrecision(er *registry.EntityRegistry, entityID string) *int64 {
	so := optionDict(er.Get(entityID), optionsKey)
	if so == nil || so.Len() == 0 {
		return nil
	}
	if v, ok := so.GetStr(displayPrecKey); ok && v != nil {
		if n, ok := v.(int64); ok {
			return &n
		}
	}
	if v, ok := so.GetStr(suggestedPrecKey); ok {
		if n, ok := v.(int64); ok {
			return &n
		}
	}
	return nil
}

// RoundedState returns a state rounded for presentation to the display
// precision of the sensor's registry options (async_rounded_state).
func RoundedState(er *registry.EntityRegistry, entityID, state string) string {
	p := displayPrecision(er, entityID)
	if p == nil {
		return state
	}
	f, err := pyval.ParseFloat(state)
	if err != nil {
		return state
	}
	out, err := pyval.Format(f, "."+pyval.Str(*p)+"f")
	if err != nil {
		return state
	}
	// The "z" option: negative zero after rounding is shown as zero.
	if strings.HasPrefix(out, "-") && strings.Trim(out[1:], "0.") == "" {
		out = out[1:]
	}
	return out
}

// ParseDateDatetime parses a rendered timestamp or date for a sensor of
// the given device class, logging and returning nil when it is invalid
// (async_parse_date_datetime). The result is a pyval.DateTime or a
// pyval.Date.
func ParseDateDatetime(h interface{ Warn(string, ...any) }, value, entityID string, deviceClass *string) any {
	if deviceClass != nil && (*deviceClass == DeviceClassTimestamp || *deviceClass == DeviceClassUptime) {
		dt, ok := dtutil.ParseDatetime(value)
		if !ok {
			h.Warn(entityID + " rendered invalid timestamp: " + value)
			return nil
		}
		if dt.Naive() {
			h.Warn(entityID + " rendered timestamp without timezone: " + value)
			return nil
		}
		return dt
	}
	if d, ok := dtutil.ParseDate(value); ok {
		return d
	}
	h.Warn(entityID + " rendered invalid date " + value)
	return nil
}
