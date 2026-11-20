package group

import (
	"context"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// previewEntity is a helper group entity as group/start_preview uses it.
type previewEntity interface {
	entity.Entity
	Preview(cb func(state string, attrs *pyval.Dict)) (cancel func())
}

func named(b *entity.Base, uid *string, name string) {
	b.Attr.UniqueID = uid
	b.Attr.Name = entity.Set(&name)
	b.Attr.Available = entity.Set(false)
}

// BinarySensorGroup is group/binary_sensor.py's BinarySensorGroup.
type BinarySensorGroup struct {
	binarysensor.Entity
	member
	all bool
}

func newBinarySensorGroup(h *core.Hass, uid *string, name string, deviceClass *string, ids []string, all bool) *BinarySensorGroup {
	e := &BinarySensorGroup{all: all}
	e.init(h, e, ids, e.updateGroup)
	named(&e.Base, uid, name)
	e.Attr.DeviceClass = entity.Set(deviceClass)
	return e
}

func (e *BinarySensorGroup) updateGroup() {
	states := e.memberStates()
	e.Attr.Available = entity.Set(anyAvailable(states))
	e.AttrIsOn = onOffState(states, e.all)
}

// AddedToHass implements entity.AddedToHass.
func (e *BinarySensorGroup) AddedToHass(context.Context) error { e.added(); return nil }

// ButtonGroup is group/button.py's ButtonGroup.
type ButtonGroup struct {
	button.Entity
	member
}

func newButtonGroup(h *core.Hass, uid *string, name string, ids []string) *ButtonGroup {
	e := &ButtonGroup{}
	e.init(h, e, ids, e.updateGroup)
	named(&e.Base, uid, name)
	return e
}

func (e *ButtonGroup) updateGroup() {
	e.Attr.Available = entity.Set(anyAvailable(e.memberStates()))
}

// AddedToHass implements entity.AddedToHass.
func (e *ButtonGroup) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.added()
	return nil
}

// Press implements button.Presser: press every member.
func (e *ButtonGroup) Press(ctx context.Context) error {
	return e.forward(ctx, button.Domain, button.ServicePress)
}

// forward calls a member domain's service on the members, blocking, in
// the entity's context.
func (m *member) forward(ctx context.Context, domain, service string) error {
	_, err := m.hass.Services.Call(ctx, domain, service, pyval.DictOf("entity_id", strList(m.ids)),
		core.CallOptions{Blocking: true, Context: m.self.EntityBase().Context()})
	return err
}

// SwitchGroup is group/switch.py's SwitchGroup.
type SwitchGroup struct {
	switchcomp.Entity
	member
	all bool
}

func newSwitchGroup(h *core.Hass, uid *string, name string, ids []string, all bool) *SwitchGroup {
	e := &SwitchGroup{all: all}
	e.init(h, e, ids, e.updateGroup)
	named(&e.Base, uid, name)
	return e
}

func (e *SwitchGroup) updateGroup() {
	states := e.memberStates()
	e.Attr.AssumedState = assumedFromMembers(states)
	e.AttrIsOn = onOffState(states, e.all)
	e.Attr.Available = entity.Set(anyAvailable(states))
}

// AddedToHass implements entity.AddedToHass.
func (e *SwitchGroup) AddedToHass(context.Context) error { e.added(); return nil }

// TurnOn implements entity.TurnOner.
func (e *SwitchGroup) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	return e.forward(ctx, switchcomp.Domain, entity.ServiceTurnOn)
}

// TurnOff implements entity.TurnOffer.
func (e *SwitchGroup) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return e.forward(ctx, switchcomp.Domain, entity.ServiceTurnOff)
}
