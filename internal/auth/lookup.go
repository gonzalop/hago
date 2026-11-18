package auth

import "github.com/gonzalop/hago/internal/registry"

// RegistryLookup resolves entity policies against the entity and device
// registries.
func RegistryLookup(r *registry.Registries) PermissionLookup { return registryLookup{r} }

type registryLookup struct{ r *registry.Registries }

func (l registryLookup) EntityDeviceID(entityID string) string {
	e := l.r.Entities.Get(entityID)
	if e == nil || e.DeviceID == nil {
		return ""
	}
	return *e.DeviceID
}

func (l registryLookup) DeviceEffectiveAreaID(deviceID string) string {
	d := l.r.Devices.Get(deviceID)
	if d == nil {
		return ""
	}
	if a := l.r.Devices.EffectiveAreaID(d); a != nil {
		return *a
	}
	return ""
}
