package zwavejs

import (
	"context"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
)

// supportedPlatforms lists the entity platforms implemented by zwave_js.
// Stage 8e adds climate, cover, fan, humidifier, light, lock, siren, and update.
var supportedPlatforms = []string{
	"binary_sensor",
	"button",
	"event",
	"number",
	"select",
	"sensor",
	"switch",
}

func (z *ZWaveJS) platformSetups() map[string]configentries.PlatformSetup {
	setups := make(map[string]configentries.PlatformSetup, len(supportedPlatforms))
	for _, domain := range supportedPlatforms {
		d := domain
		setups[d] = func(_ context.Context, entry *configentries.Entry, p *entity.Platform) error {
			rt := z.Runtime(entry.EntryID)
			if rt == nil {
				return nil
			}
			rt.registerPlatform(d, p)
			return nil
		}
	}
	return setups
}

func buildEntitiesForPlatform(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	switch info.Platform {
	case "binary_sensor":
		return buildBinarySensorEntities(rt, info)
	case "button":
		return buildButtonEntities(rt, info)
	case "event":
		return buildEventEntities(rt, info)
	case "number":
		return buildNumberEntities(rt, info)
	case "select":
		return buildSelectEntities(rt, info)
	case "sensor":
		return buildSensorEntities(rt, info)
	case "switch":
		return buildSwitchEntities(rt, info)
	default:
		return nil
	}
}
