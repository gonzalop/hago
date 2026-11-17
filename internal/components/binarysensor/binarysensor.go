// Package binarysensor is the binary_sensor domain
// (homeassistant/components/binary_sensor): sensors with an on/off state.
package binarysensor

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the binary_sensor domain.
const Domain = "binary_sensor"

// ScanInterval is the polling interval of binary sensor platforms.
const ScanInterval = 30 * time.Second

// Device classes (BinarySensorDeviceClass).
const (
	DeviceClassBattery         = "battery"
	DeviceClassBatteryCharging = "battery_charging"
	DeviceClassCO              = "carbon_monoxide"
	DeviceClassCold            = "cold"
	DeviceClassConnectivity    = "connectivity"
	DeviceClassDoor            = "door"
	DeviceClassGarageDoor      = "garage_door"
	DeviceClassGas             = "gas"
	DeviceClassGlassBreak      = "glass_break"
	DeviceClassHeat            = "heat"
	DeviceClassLight           = "light"
	DeviceClassLock            = "lock"
	DeviceClassMoisture        = "moisture"
	DeviceClassMotion          = "motion"
	DeviceClassMoving          = "moving"
	DeviceClassOccupancy       = "occupancy"
	DeviceClassOpening         = "opening"
	DeviceClassPlug            = "plug"
	DeviceClassPower           = "power"
	DeviceClassPresence        = "presence"
	DeviceClassProblem         = "problem"
	DeviceClassRunning         = "running"
	DeviceClassSafety          = "safety"
	DeviceClassSmoke           = "smoke"
	DeviceClassSound           = "sound"
	DeviceClassTamper          = "tamper"
	DeviceClassUpdate          = "update"
	DeviceClassVibration       = "vibration"
	DeviceClassWindow          = "window"
)

// DeviceClasses lists the device classes (DEVICE_CLASSES).
var DeviceClasses = []string{
	DeviceClassBattery, DeviceClassBatteryCharging, DeviceClassCO, DeviceClassCold,
	DeviceClassConnectivity, DeviceClassDoor, DeviceClassGarageDoor, DeviceClassGas,
	DeviceClassGlassBreak, DeviceClassHeat, DeviceClassLight, DeviceClassLock,
	DeviceClassMoisture, DeviceClassMotion, DeviceClassMoving, DeviceClassOccupancy,
	DeviceClassOpening, DeviceClassPlug, DeviceClassPower, DeviceClassPresence,
	DeviceClassProblem, DeviceClassRunning, DeviceClassSafety, DeviceClassSmoke,
	DeviceClassSound, DeviceClassTamper, DeviceClassUpdate, DeviceClassVibration,
	DeviceClassWindow,
}

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceEnum("BinarySensorDeviceClass", DeviceClasses...))

// Entity is the base of binary sensor entities (BinarySensorEntity). Set
// AttrIsOn (or override IsOn); the state is "on", "off" or unknown.
//
// HA's BinarySensorEntity is not a ToggleEntity, but its final state is
// derived from is_on exactly like one, so this embeds entity.Toggle to get
// that state with IsOn overrides honoured. The domain registers no
// services. Its description is entity.Description (device_class is the
// only field BinarySensorEntityDescription adds, and the base has it).
type Entity struct {
	entity.Toggle
}

// DefaultToDeviceClassName names an unnamed entity after its device class
// when it has one (_default_to_device_class_name).
func (e *Entity) DefaultToDeviceClassName() bool {
	var self entity.Entity = e
	if s := e.Self(); s != nil {
		self = s
	}
	return self.DeviceClass() != nil
}

// AddedToHass rejects an entity in the config category
// (async_internal_added_to_hass). An integration that implements its own
// AddedToHass must call this one first.
func (e *Entity) AddedToHass(context.Context) error {
	var cat *string
	e.Mutate(func() {
		var self entity.Entity = e
		if s := e.Self(); s != nil {
			self = s
		}
		cat = self.EntityCategory()
	})
	if cat != nil && *cat == "config" {
		return &core.HomeAssistantError{Msg: "Entity " + e.EntityID() + " cannot be added as the entity category is set to config"}
	}
	return nil
}

// Setup creates the binary_sensor component (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	return m.NewComponent(Domain, ScanInterval)
}
