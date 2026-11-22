package core

import (
	"fmt"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// The Python attributes of State, Event and Context, for templates that
// read the trigger variables (trigger.to_state.state, trigger.event.data).

func utcDateTime(t time.Time) pyval.DateTime { return pyval.FromInstant(t, pyval.UTC) }

// PyType implements pyval.Typer.
func (*State) PyType() string { return "State" }

// PyModule is the Python module of State.
func (*State) PyModule() string { return "homeassistant.core" }

// PyRepr is State.__repr__.
// shortcut: last_changed shows in UTC (HA uses the local time zone).
func (s *State) PyRepr() string {
	attrs := ""
	if s.Attributes.Len() > 0 {
		parts := make([]string, s.Attributes.Len())
		for i := range s.Attributes.Len() {
			k, v := s.Attributes.At(i)
			parts[i] = pyval.Str(k) + "=" + pyval.Str(v)
		}
		attrs = "; " + strings.Join(parts, ", ")
	}
	return fmt.Sprintf("<state %s=%s%s @ %s>", s.EntityID, s.State, attrs, utcDateTime(s.LastChanged).IsoFormat("T"))
}

// PyStr is str(State).
func (s *State) PyStr() string { return s.PyRepr() }

// PyGetAttr implements pyval.Attrer.
func (s *State) PyGetAttr(name string) (any, bool) {
	switch name {
	case "entity_id":
		return s.EntityID, true
	case "state":
		return s.State, true
	case "attributes":
		return s.Attributes, true
	case "last_changed":
		return utcDateTime(s.LastChanged), true
	case "last_updated":
		return utcDateTime(s.LastUpdated), true
	case "last_reported":
		return utcDateTime(s.LastReported()), true
	case "last_changed_timestamp":
		return utcDateTime(s.LastChanged).Timestamp(), true
	case "last_updated_timestamp":
		return utcDateTime(s.LastUpdated).Timestamp(), true
	case "last_reported_timestamp":
		return utcDateTime(s.LastReported()).Timestamp(), true
	case "context":
		return s.Context, true
	case "domain":
		return s.Domain, true
	case "object_id":
		return s.ObjectID, true
	case "name":
		return s.Name(), true
	case "as_dict":
		return &pyval.Func{Name: "as_dict", Fn: func([]any, []pyval.Kwarg) (any, error) { return s.AsDict(), nil }}, true
	}
	return nil, false
}

// PyType implements pyval.Typer.
func (*Event) PyType() string { return "Event" }

// PyModule is the Python module of Event.
func (*Event) PyModule() string { return "homeassistant.core" }

// PyRepr is Event.__repr__.
func (e *Event) PyRepr() string { return e.Repr() }

// PyStr is str(Event).
func (e *Event) PyStr() string { return e.Repr() }

// PyGetAttr implements pyval.Attrer.
func (e *Event) PyGetAttr(name string) (any, bool) {
	switch name {
	case "event_type":
		return e.Type, true
	case "data":
		if e.Data == nil {
			return pyval.NewDict(), true
		}
		return e.Data, true
	case "origin":
		return string(e.Origin), true
	case "time_fired":
		return utcDateTime(e.TimeFired), true
	case "time_fired_timestamp":
		return utcDateTime(e.TimeFired).Timestamp(), true
	case "context":
		return e.Context, true
	case "as_dict":
		return &pyval.Func{Name: "as_dict", Fn: func([]any, []pyval.Kwarg) (any, error) { return e.AsDict(), nil }}, true
	}
	return nil, false
}

// PyType implements pyval.Typer.
func (*Context) PyType() string { return "Context" }

// PyModule is the Python module of Context.
func (*Context) PyModule() string { return "homeassistant.core" }

// PyGetAttr implements pyval.Attrer.
func (c *Context) PyGetAttr(name string) (any, bool) {
	switch name {
	case "id", "user_id", "parent_id":
		v, _ := c.AsDict().GetStr(name)
		return v, true
	case "as_dict":
		return &pyval.Func{Name: "as_dict", Fn: func([]any, []pyval.Kwarg) (any, error) { return c.AsDict(), nil }}, true
	}
	return nil, false
}
