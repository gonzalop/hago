// Package switchcomp is the switch domain (homeassistant/components/switch):
// toggle entities controlled remotely.
package switchcomp

import (
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the switch domain.
const Domain = "switch"

// ScanInterval is the polling interval of switch platforms.
const ScanInterval = 30 * time.Second

// Device classes (SwitchDeviceClass).
const (
	DeviceClassOutlet = "outlet"
	DeviceClassSwitch = "switch"
)

// DeviceClasses lists the device classes.
var DeviceClasses = []string{DeviceClassOutlet, DeviceClassSwitch}

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceEnum("SwitchDeviceClass", DeviceClasses...))

// Entity is the base of switch entities (SwitchEntity): a toggle entity.
// Embed it, set AttrIsOn (or override IsOn) and implement entity.TurnOner
// and entity.TurnOffer.
type Entity struct {
	entity.Toggle
}

// Setup creates the switch component and registers its services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	entity.ToggleServices(c)
	return c
}

// IsOn reports whether a switch is on (is_on).
func IsOn(h *core.Hass, entityID string) bool {
	return h.States.IsState(entityID, entity.StateOn)
}
