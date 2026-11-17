// Package button is the button domain (homeassistant/components/button):
// stateless entities that can be pressed. The state is the time of the
// last press, restored across restarts.
package button

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the button domain.
const Domain = "button"

// ScanInterval is the polling interval of button platforms.
const ScanInterval = 30 * time.Second

// ServicePress is the press service.
const ServicePress = "press"

// Device classes (ButtonDeviceClass).
const (
	DeviceClassIdentify = "identify"
	DeviceClassRestart  = "restart"
	DeviceClassUpdate   = "update"
)

// DeviceClasses lists the device classes.
var DeviceClasses = []string{DeviceClassIdentify, DeviceClassRestart, DeviceClassUpdate}

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceEnum("ButtonDeviceClass", DeviceClasses...))

// Presser is async_press: press the button.
type Presser interface {
	Press(ctx context.Context) error
}

// Entity is the base of button entities (ButtonEntity), a restore entity
// whose state is the ISO timestamp of the last press. Implement Presser.
// Its description is entity.Description (device_class is the only field
// ButtonEntityDescription adds). Buttons do not poll unless
// Attr.ShouldPoll is set.
type Entity struct {
	entity.Base
	entity.Restore

	lastPressed *string // __last_pressed_isoformat
}

// ShouldPoll is false unless Attr.ShouldPoll is set (_attr_should_poll).
func (e *Entity) ShouldPoll() bool {
	v, ok := e.Attr.ShouldPoll.Get()
	return ok && v
}

// State is the ISO timestamp of the last press, or nil (final).
func (e *Entity) State() any {
	if e.lastPressed == nil {
		return nil
	}
	return *e.lastPressed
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

// AddedToHass restores the last press (async_internal_added_to_hass). An
// integration that implements its own AddedToHass must call this one.
func (e *Entity) AddedToHass(context.Context) error {
	if st := e.LastState(); st != nil && st.State != entity.StateUnavailable {
		s := st.State
		e.Mutate(func() { e.lastPressed = &s })
	}
	return nil
}

// HandlePress records the press time, writes the state and presses the
// button (_async_press_action). e is the entity as added.
func HandlePress(ctx context.Context, e entity.Entity) error {
	b, ok := baseOf(e)
	if !ok {
		return entity.ErrNotImplemented
	}
	now := core.IsoFormat(b.Hass().Now().UTC())
	entity.Apply(e, func() { b.lastPressed = &now })
	if p, ok := e.(Presser); ok {
		return p.Press(ctx)
	}
	return entity.ErrNotImplemented
}

type buttonEntity interface{ button() *Entity }

func (e *Entity) button() *Entity { return e }

func baseOf(e entity.Entity) (*Entity, bool) {
	if b, ok := e.(buttonEntity); ok {
		return b.button(), true
	}
	return nil, false
}

// Setup creates the button component and registers the press service
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServicePress, entity.Service{
		Func: func(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
			return nil, HandlePress(ctx, e)
		},
	})
	return c
}
