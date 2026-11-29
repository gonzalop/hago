package group

import (
	"context"
	"slices"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/notify"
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
	return m.call(ctx, domain, service, pyval.DictOf("entity_id", pyval.StrList(m.ids)))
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

// EventGroup is group/event.py's EventGroup.
type EventGroup struct {
	event.Entity
	member
}

func newEventGroup(h *core.Hass, uid *string, name string, ids []string) *EventGroup {
	e := &EventGroup{}
	e.init(h, e, ids, e.updateGroup)
	named(&e.Base, uid, name)
	e.AttrEventTypes = []string{}
	return e
}

func (e *EventGroup) updateGroup() {
	states := e.memberStates()
	if len(states) == 0 {
		e.Attr.Available = entity.Set(false)
		return
	}
	seen := map[string]bool{}
	var types []string
	for _, st := range states {
		if raw, _ := st.Attributes.GetStr(event.AttrEventTypes); raw != nil {
			for _, item := range seq(raw) {
				if s, ok := item.(string); ok && !seen[s] {
					seen[s] = true
					types = append(types, s)
				}
			}
		}
	}
	slices.Sort(types)
	if types == nil {
		types = []string{}
	}
	e.AttrEventTypes = types
	e.Attr.Available = entity.Set(anyAvailable(states))
}

// AddedToHass implements entity.AddedToHass: restores the last event, tracks
// member state changes to re-fire events, and refreshes on start.
func (e *EventGroup) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.OnRemove(e.hass.TrackStateChangeEvent(e.ids, func(ev *core.Event) {
		if !e.hass.State().IsRunning() {
			return
		}
		e.SetContext(ev.Context)
		e.Mutate(func() {
			e.updateGroup()
			oldRaw, _ := ev.Data.GetStr("old_state")
			newRaw, _ := ev.Data.GetStr("new_state")
			oldSt, _ := oldRaw.(*core.State)
			newSt, _ := newRaw.(*core.State)
			if oldSt == nil || oldSt.State == entity.StateUnavailable || oldSt.State == entity.StateUnknown {
				return
			}
			if newSt == nil || newSt.State == entity.StateUnavailable || newSt.State == entity.StateUnknown {
				return
			}
			etRaw, _ := newSt.Attributes.GetStr(event.AttrEventType)
			eventType, _ := etRaw.(string)
			if eventType == "" {
				return
			}
			attrs := newSt.Attributes.Copy()
			attrs.Delete(event.AttrEventType)
			attrs.Delete(event.AttrEventTypes)
			attrs.Delete("device_class")
			attrs.Delete("friendly_name")
			_ = e.TriggerEvent(eventType, attrs)
		})
		entity.WriteState(e)
	}))
	e.OnRemove(atStart(e.hass, e.refresh))
	return nil
}

// LockGroup is group/lock.py's LockGroup.
type LockGroup struct {
	lock.Entity
	member
}

func newLockGroup(h *core.Hass, uid *string, name string, ids []string) *LockGroup {
	e := &LockGroup{}
	e.init(h, e, ids, e.updateGroup)
	named(&e.Base, uid, name)
	sf := lock.FeatureOpen
	e.Attr.SupportedFeatures = &sf
	return e
}

// GroupMemberEntityIDs implements entity.GenericGroup so target expansion
// replaces the lock group's entity_id with its members.
func (e *LockGroup) GroupMemberEntityIDs() []string { return e.ids }

// AddedToHass implements entity.AddedToHass.
func (e *LockGroup) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.added()
	return nil
}

func (e *LockGroup) updateGroup() {
	states := e.memberStates()
	valid := false
	for _, st := range states {
		if st.State != entity.StateUnknown && st.State != entity.StateUnavailable {
			valid = true
			break
		}
	}
	if !valid {
		e.AttrIsJammed = nil
		e.AttrIsLocking = nil
		e.AttrIsOpening = nil
		e.AttrIsOpen = nil
		e.AttrIsUnlocking = nil
		e.AttrIsLocked = nil
	} else {
		jammed, locking, opening, open, unlocking := false, false, false, false, false
		locked := true
		for _, st := range states {
			switch st.State {
			case lock.StateJammed:
				jammed = true
			case lock.StateLocking:
				locking = true
			case lock.StateOpening:
				opening = true
			case lock.StateOpen:
				open = true
			case lock.StateUnlocking:
				unlocking = true
			}
			if st.State != lock.StateLocked {
				locked = false
			}
		}
		e.AttrIsJammed = &jammed
		e.AttrIsLocking = &locking
		e.AttrIsOpening = &opening
		e.AttrIsOpen = &open
		e.AttrIsUnlocking = &unlocking
		e.AttrIsLocked = &locked
	}
	e.Attr.Available = entity.Set(anyAvailable(states))
}

// NotifyGroup is group/notify.py's NotifyGroup.
type NotifyGroup struct {
	notify.Entity
	member
}

func newNotifyGroup(h *core.Hass, uid *string, name string, ids []string) *NotifyGroup {
	e := &NotifyGroup{}
	e.init(h, e, ids, e.updateGroup)
	named(&e.Base, uid, name)
	return e
}

// AddedToHass implements entity.AddedToHass.
func (e *NotifyGroup) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.added()
	return nil
}

// SendMessage implements notify.Sender.
func (e *NotifyGroup) SendMessage(ctx context.Context, message string, title *string) error {
	data := pyval.DictOf(notify.AttrMessage, message, "entity_id", pyval.StrList(e.ids))
	var hasTitle bool
	e.Mutate(func() {
		hasTitle = e.Attr.SupportedFeatures != nil && (*e.Attr.SupportedFeatures)&notify.FeatureTitle != 0
	})
	if title != nil && hasTitle {
		_ = data.Set(notify.AttrTitle, *title)
	}
	return e.call(ctx, notify.Domain, notify.ServiceSendMessage, data)
}

func (e *NotifyGroup) updateGroup() {
	states := e.memberStates()
	e.Attr.Available = entity.Set(anyAvailable(states))

	sf := notify.FeatureTitle
	for _, id := range e.ids {
		st := e.hass.States.Get(id)
		if st == nil {
			sf &^= notify.FeatureTitle
			break
		}
		v, _ := st.Attributes.GetStr("supported_features")
		f, _ := v.(int64)
		if f&notify.FeatureTitle == 0 {
			sf &^= notify.FeatureTitle
			break
		}
	}
	e.Attr.SupportedFeatures = &sf
}
