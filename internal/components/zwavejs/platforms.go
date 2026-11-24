package zwavejs

import (
	"context"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
)

// supportedPlatforms lists all 15 entity platforms implemented by zwave_js.
var supportedPlatforms = []string{
	"binary_sensor",
	"button",
	"climate",
	"cover",
	"event",
	"fan",
	"humidifier",
	"light",
	"lock",
	"number",
	"select",
	"sensor",
	"siren",
	"switch",
	"update",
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
	case "climate":
		return buildClimateEntities(rt, info)
	case "cover":
		return buildCoverEntities(rt, info)
	case "event":
		return buildEventEntities(rt, info)
	case "fan":
		return buildFanEntities(rt, info)
	case "humidifier":
		return buildHumidifierEntities(rt, info)
	case "light":
		return buildLightEntities(rt, info)
	case "lock":
		return buildLockEntities(rt, info)
	case "number":
		return buildNumberEntities(rt, info)
	case "select":
		return buildSelectEntities(rt, info)
	case "sensor":
		return buildSensorEntities(rt, info)
	case "siren":
		return buildSirenEntities(rt, info)
	case "switch":
		return buildSwitchEntities(rt, info)
	default:
		return nil
	}
}
