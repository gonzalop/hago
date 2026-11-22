package mqtt

// This file is HA's components/mqtt/event.py.

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// event are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) event() (yaml, discovery schema.Validator) {
	fields := append(append(roFields(s.env),
		f(optional("device_class"), event.DeviceClassesSchema),
		f(optional("name"), schema.Any(schema.Literal(nil), str)),
		f(schema.Required("event_types"), schema.All(schema.EnsureList, schema.ListOf(str))),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttEvent is MqttEvent.
type mqttEvent struct {
	event.Entity
	mqttEntity

	tpl *valueTemplate
	// events counts the triggered events, for the state write.
	events int
}

func newEvent(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	e := &mqttEvent{}
	e.init(e, m, event.Domain, "MQTT Event", conf, entry, disc, []string{event.AttrEventType, event.AttrEventTypes})
	return e
}

// setupFromConfig is MqttEvent._setup_from_config.
func (e *mqttEvent) setupFromConfig(conf *pyval.Dict) {
	e.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
	types := []string{}
	if l, ok := conf.GetStr("event_types"); ok {
		for _, t := range l.(*pyval.List).Items {
			types = append(types, pyval.Str(t))
		}
	}
	e.AttrEventTypes = types
	e.tpl = e.newValueTemplate(conf, "value_template", nil)
}

// eventReceived is _event_received.
func (e *mqttEvent) eventReceived(msg receiveMessage) error {
	if msg.Retain {
		e.m.log.Debug(fmt.Sprintf("Ignoring event trigger from replayed retained payload '%s' on topic %s",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic))
		return nil
	}
	p, err := e.tpl.render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	payload := pyPayload(p)
	if s, isStr := payload.(string); !pyval.Truthy(payload) || p == sentinelDefault ||
		isStr && (s == payloadNone || s == "{}") {
		e.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' after rendering for topic %s", pyval.Str(payload), msg.Topic))
		return nil
	}
	var raw []byte
	switch x := payload.(type) {
	case string:
		raw = []byte(x)
	case pyval.Bytes:
		raw = x
	}
	j, err := pyval.FromJSON(raw)
	if err != nil {
		e.m.log.Warn(fmt.Sprintf("No valid JSON event payload detected, value after processing payload '%s' on topic %s",
			pyval.Str(payload), msg.Topic))
		return nil
	}
	attrs, ok := j.(*pyval.Dict)
	if !ok {
		// json_loads_object's ValueError escapes the callback.
		// shortcut: the message without the traceback.
		e.m.log.Error(fmt.Sprintf("Exception in _event_received when handling msg on '%s': '%s'",
			msg.Topic, pyval.Str(pyPayload(msg.Payload))))
		return nil
	}
	t, ok := attrs.GetStr(event.AttrEventType)
	if !ok {
		e.m.log.Warn(fmt.Sprintf("`event_type` missing in JSON event payload, '%s' on topic %s", pyval.Str(payload), msg.Topic))
		return nil
	}
	attrs.Delete(event.AttrEventType)
	eventType := pyval.Str(t)
	e.m.log.Debug(fmt.Sprintf("JSON event data detected after processing payload '%s' on topic %s, type %s, attributes %s",
		pyval.Str(payload), msg.Topic, eventType, pyval.Repr(attrs)))
	if err := e.TriggerEvent(eventType, attrs); err != nil {
		e.m.log.Warn(fmt.Sprintf("Invalid event type %s for %s received on topic %s, payload %s",
			eventType, e.EntityID(), msg.Topic, pyval.Str(payload)))
		return nil
	}
	e.events++
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (e *mqttEvent) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	e.addSubscription(out, "state_topic", e.eventReceived, func() any { return e.events })
	return out
}

// Available implements entity.Entity.
func (e *mqttEvent) Available() bool { return e.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (e *mqttEvent) PrepareToAddToHass(context.Context) error {
	e.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (e *mqttEvent) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (e *mqttEvent) WillRemoveFromHass(context.Context) { e.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (e *mqttEvent) RemovedFromRegistry(ctx context.Context) { e.removedFromRegistry(ctx) }
