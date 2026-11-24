package mobileapp

import (
	"github.com/gonzalop/hago/internal/components/logbook"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	iosEventZoneEntered = "ios.zone_entered"
	iosEventZoneExited  = "ios.zone_exited"
)

var eventDescriptions = map[string]string{
	iosEventZoneEntered: "entered zone",
	iosEventZoneExited:  "exited zone",
}

func newLogbookDescriber(h *core.Hass) logbook.Describer {
	return func(ev *logbook.LazyEvent) *pyval.Dict {
		desc := eventDescriptions[ev.EventType]
		data := ev.Data
		var zoneEntityID, sourceName string
		if data != nil {
			if z, ok := data.GetStr("zone"); ok && z != nil {
				zoneEntityID = pyval.Str(z)
			}
			if n, ok := data.GetStr("sourceDeviceName"); ok && n != nil {
				sourceName = pyval.Str(n)
			} else if id, ok := data.GetStr("sourceDeviceID"); ok && id != nil {
				sourceName = pyval.Str(id)
			}
		}
		var zoneName, zoneIcon string
		if zoneEntityID != "" && h != nil {
			if st := h.States.Get(zoneEntityID); st != nil {
				if fn, ok := st.Attributes.GetStr("friendly_name"); ok && fn != nil {
					zoneName = pyval.Str(fn)
				}
				if ic, ok := st.Attributes.GetStr("icon"); ok && ic != nil {
					zoneIcon = pyval.Str(ic)
				}
			}
		}
		displayZone := zoneName
		if displayZone == "" {
			displayZone = zoneEntityID
		}
		if zoneIcon == "" {
			zoneIcon = "mdi:crosshairs-gps"
		}
		out := pyval.DictOf(
			"name", sourceName,
			"message", desc+" "+displayZone,
			"icon", zoneIcon,
		)
		if zoneEntityID != "" {
			_ = out.Set("entity_id", zoneEntityID)
		}
		return out
	}
}

func registerLogbook(h *core.Hass) {
	describe := newLogbookDescriber(h)
	logbook.RegisterDescriber(Domain, iosEventZoneEntered, describe)
	logbook.RegisterDescriber(Domain, iosEventZoneExited, describe)
}
