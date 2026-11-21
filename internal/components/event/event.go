// Package event is the event domain (homeassistant/components/event):
// stateless entities whose state is the time of the last event, with its
// type and attributes, restored across restarts.
//
// shortcut: no event.received trigger (triggers wait for stage 5), no
// template event platform (_event_types_known is always true), and an
// entity without event types has none instead of raising AttributeError.
package event

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the event domain.
const Domain = "event"

// ScanInterval is the polling interval of event platforms.
const ScanInterval = 30 * time.Second

// Attributes (EventEntityStateAttribute, EventEntityCapabilityAttribute).
const (
	AttrEventType  = "event_type"
	AttrEventTypes = "event_types"
	AttrPressCount = "press_count"
)

// Device classes (EventDeviceClass).
const (
	DeviceClassDoorbell = "doorbell"
	DeviceClassButton   = "button"
	DeviceClassMotion   = "motion"
)

// DoorbellEventTypeRing is DoorbellEventType.RING.
const DoorbellEventTypeRing = "ring"

// DeviceClasses lists EventDeviceClass.
var DeviceClasses = []string{DeviceClassDoorbell, DeviceClassButton, DeviceClassMotion}

// DeviceClassesSchema validates a device class (vol.All(vol.Lower,
// vol.Coerce(EventDeviceClass))).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceEnum("EventDeviceClass", DeviceClasses...))

var unrecorded = []string{AttrEventTypes}

// Event is an event entity: Entity's properties, which an integration
// overrides by defining the method on its own type.
type Event interface {
	entity.Entity
	// EventEntity returns the embedded Entity.
	EventEntity() *Entity
	EventTypes() []string
}

// Description is EventEntityDescription.
type Description struct {
	entity.Description
	EventTypes []string
}

// Entity is the base of event entities (EventEntity, a RestoreEntity).
// Embed it, set AttrEventTypes (or override EventTypes) and call
// TriggerEvent. An integration that implements AddedToHass must call
// Entity's.
type Entity struct {
	entity.Base
	entity.Restore
	// EntityDescription is the event description; set it with
	// SetDescription.
	EntityDescription *Description
	// AttrEventTypes is _attr_event_types; nil when unset.
	AttrEventTypes []string

	lastTriggered   *time.Time
	lastType        *string
	lastAttrs       *pyval.Dict
	doorbellChecked bool
}

var _ Event = (*Entity)(nil)

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

// EventEntity implements Event.
func (e *Entity) EventEntity() *Entity { return e }

// EventTypes implements Event: the attribute, then the description's.
func (e *Entity) EventTypes() []string {
	if e.AttrEventTypes != nil {
		return e.AttrEventTypes
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.EventTypes
	}
	return nil
}

func (e *Entity) self() Event {
	if v, ok := e.Self().(Event); ok && v.EventEntity() == e {
		return v
	}
	return e
}

// TriggerEvent is _trigger_event (final): it records an event of a listed
// type, its time strictly after the previous one. Call it inside Mutate,
// then write the state.
func (e *Entity) TriggerEvent(eventType string, attrs *pyval.Dict) error {
	if !slices.Contains(e.self().EventTypes(), eventType) {
		return pyval.ValueError("Invalid event type %s for %s", eventType, e.EntityID())
	}
	now := e.Hass().Now().UTC()
	if last := e.lastTriggered; last != nil {
		now = later(now, last.Add(time.Millisecond))
	}
	e.lastTriggered, e.lastType, e.lastAttrs = &now, &eventType, attrs
	return nil
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// DefaultToDeviceClassName names an unnamed entity after its device class
// when it has one (_default_to_device_class_name).
func (e *Entity) DefaultToDeviceClassName() bool { return e.self().DeviceClass() != nil }

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

// CapabilityAttributes lists the event types (final).
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	types := pyval.NewList()
	for _, t := range e.self().EventTypes() {
		types.Items = append(types.Items, t)
	}
	return pyval.DictOf(AttrEventTypes, types)
}

// State is the time of the last event with milliseconds, or nil (final).
// The first state write of a doorbell without the ring type warns
// (_async_write_ha_state).
func (e *Entity) State() any {
	u := e.self()
	if !e.doorbellChecked {
		if dc := u.DeviceClass(); dc != nil && *dc == DeviceClassDoorbell {
			e.doorbellChecked = true
			if !slices.Contains(u.EventTypes(), DoorbellEventTypeRing) {
				e.warn(fmt.Sprintf("Entity %s is a doorbell event entity but does not support the '%s' event type. "+
					"This will stop working in Home Assistant 2027.4, please %s",
					e.EntityID(), DoorbellEventTypeRing, e.SuggestReportIssue()))
			}
		}
	}
	if e.lastTriggered == nil {
		return nil
	}
	return e.lastTriggered.Format("2006-01-02T15:04:05.000-07:00")
}

// StateAttributes is the last event type and its attributes (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	var t any
	if e.lastType != nil {
		t = *e.lastType
	}
	d := pyval.DictOf(AttrEventType, t)
	if a := e.lastAttrs; a != nil {
		for i := range a.Len() {
			k, v := a.At(i)
			_ = d.Set(k, v)
		}
	}
	return d
}

func (e *Entity) warn(msg string) {
	if h := e.Hass(); h != nil {
		h.Log.Warn(msg, "logger", "homeassistant.components."+Domain)
	}
}

// ExtraStoredData is EventExtraStoredData.
type ExtraStoredData struct {
	LastEventType       *string
	LastEventAttributes *pyval.Dict
}

// AsDict implements entity.ExtraStoredData.
func (d *ExtraStoredData) AsDict() *pyval.Dict {
	var t, a any
	if d.LastEventType != nil {
		t = *d.LastEventType
	}
	if d.LastEventAttributes != nil {
		a = d.LastEventAttributes
	}
	return pyval.DictOf("last_event_type", t, "last_event_attributes", a)
}

// ExtraStoredDataFromDict is EventExtraStoredData.from_dict; nil when a key
// is missing.
func ExtraStoredDataFromDict(d *pyval.Dict) *ExtraStoredData {
	if d == nil {
		return nil
	}
	t, ok1 := d.GetStr("last_event_type")
	a, ok2 := d.GetStr("last_event_attributes")
	if !ok1 || !ok2 {
		return nil
	}
	x := &ExtraStoredData{}
	if t != nil {
		s := pyval.Str(t)
		x.LastEventType = &s
	}
	x.LastEventAttributes, _ = a.(*pyval.Dict)
	return x
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (e *Entity) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	return &ExtraStoredData{LastEventType: e.lastType, LastEventAttributes: e.lastAttrs}, nil
}

// AddedToHass restores the last event (async_internal_added_to_hass).
func (e *Entity) AddedToHass(context.Context) error {
	st, x := e.LastState(), e.LastExtraData()
	if st == nil || x == nil {
		return nil
	}
	data := ExtraStoredDataFromDict(x.AsDict())
	if data == nil {
		return nil
	}
	var restored *time.Time
	if dt, ok := dtutil.ParseDatetime(st.State); ok {
		if dt.TZ == nil {
			e.warn(fmt.Sprintf("%s restored timestamp without timezone: %s", e.EntityID(), st.State))
		} else {
			// The restored time keeps its offset, as HA's datetime.
			t := dt.Instant().In(time.FixedZone("", dt.UTCOffset()))
			restored = &t
		}
	}
	e.Mutate(func() {
		e.lastTriggered, e.lastType, e.lastAttrs = restored, data.LastEventType, data.LastEventAttributes
	})
	return nil
}

// Setup creates the event component (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	return m.NewComponent(Domain, ScanInterval)
}
