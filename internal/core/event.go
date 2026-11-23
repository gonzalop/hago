package core

import (
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// Event types fired by the core.
const (
	EventCallService             = "call_service"
	EventComponentLoaded         = "component_loaded"
	EventCoreConfigUpdate        = "core_config_updated"
	EventHomeAssistantClose      = "homeassistant_close"
	EventHomeAssistantStart      = "homeassistant_start"
	EventHomeAssistantStarted    = "homeassistant_started"
	EventHomeAssistantStop       = "homeassistant_stop"
	EventHomeAssistantFinalWrite = "homeassistant_final_write"
	EventLoggingChanged          = "logging_changed"
	EventLogbookEntry            = "logbook_entry"
	EventServiceRegistered       = "service_registered"
	EventServiceRemoved          = "service_removed"
	EventStateChanged            = "state_changed"
	EventStateReported           = "state_reported"

	// MatchAll subscribes a listener to every event type except those in
	// eventsExcludedFromMatchAll.
	MatchAll = "*"

	// MaxLengthEventType is MAX_LENGTH_EVENT_EVENT_TYPE.
	MaxLengthEventType = 64
)

var eventsExcludedFromMatchAll = map[string]bool{
	EventHomeAssistantClose: true,
	EventStateReported:      true,
}

// EventOrigin is LOCAL or REMOTE.
type EventOrigin string

// Event origins.
const (
	OriginLocal  EventOrigin = "LOCAL"
	OriginRemote EventOrigin = "REMOTE"
)

// Event is an event delivered on the bus. Data must not be modified after
// the event is fired.
type Event struct {
	Type      string
	Data      *pyval.Dict
	Origin    EventOrigin
	TimeFired time.Time
	Context   *Context

	jsonOnce sync.Once
	json     []byte
}

// AsDict returns HA's Event.as_dict representation.
func (e *Event) AsDict() *pyval.Dict {
	return pyval.DictOf(
		"event_type", e.Type,
		"data", e.Data,
		"origin", string(e.Origin),
		"time_fired", IsoFormat(e.TimeFired),
		"context", e.Context.AsDict(),
	)
}

// PyJSON implements pyval.JSONMarshaler.
func (e *Event) PyJSON() any { return e.AsDict() }

// JSON returns the cached orjson encoding of AsDict.
func (e *Event) JSON() ([]byte, error) {
	var err error
	e.jsonOnce.Do(func() { e.json, err = pyval.Orjson(e.AsDict()) })
	return e.json, err
}

// Repr mirrors Event.__repr__.
func (e *Event) Repr() string {
	var b strings.Builder
	b.WriteString("<Event ")
	b.WriteString(e.Type)
	b.WriteString("[")
	b.WriteString(string(e.Origin)[:1])
	b.WriteString("]")
	if e.Data != nil && e.Data.Len() > 0 {
		b.WriteString(": ")
		for i := range e.Data.Len() {
			if i > 0 {
				b.WriteString(", ")
			}
			k, v := e.Data.At(i)
			b.WriteString(pyval.Str(k) + "=" + pyval.Str(v))
		}
	}
	b.WriteString(">")
	return b.String()
}
