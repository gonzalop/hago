package mqtt

// This file is HA's components/mqtt/switch.py.

import (
	"context"

	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// switchPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) switchPlatform() (yaml, discovery schema.Validator) {
	fields := append(append(rwFields(), entityCommonFields(s.env, s.log)...),
		f(optional("command_template"), templateV(s.env)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_off", "OFF"), str),
		f(def("payload_on", "ON"), str),
		f(optional("state_off"), str),
		f(optional("state_on"), str),
		f(optional("value_template"), templateV(s.env)),
		f(optional("device_class"), schema.Any(switchcomp.DeviceClassesSchema, schema.Literal(nil))),
	)
	return platformSchemas(fields)
}

// platformSchemas are a platform's PLATFORM_SCHEMA_MODERN and
// DISCOVERY_SCHEMA from its fields.
func platformSchemas(fields []schema.Field, after ...schema.Validator) (yaml, discovery schema.Validator) {
	yaml = schema.All(append([]schema.Validator{schema.NewDict(schema.PreventExtra, fields...).Validate}, append(after, childDeviceHasUniqueID)...)...)
	discovery = schema.All(append([]schema.Validator{schema.NewDict(schema.RemoveExtra, fields...).Validate}, append(after, childDeviceHasUniqueID)...)...)
	return yaml, discovery
}

// mqttSwitch is MqttSwitch.
type mqttSwitch struct {
	switchcomp.Entity
	entity.Restore
	mqttEntity

	optimistic bool
	isOnMap    map[string]*bool
	cmd        *commandTemplate
	tpl        *valueTemplate
}

func newSwitch(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	s := &mqttSwitch{}
	s.init(s, m, switchcomp.Domain, "MQTT Switch", conf, entry, disc, nil)
	return s
}

// setupFromConfig is MqttSwitch._setup_from_config.
func (s *mqttSwitch) setupFromConfig(conf *pyval.Dict) {
	s.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
	on, off := getStr(conf, "state_on", ""), getStr(conf, "state_off", "")
	if on == "" {
		on = getStr(conf, "payload_on", "ON")
	}
	if off == "" {
		off = getStr(conf, "payload_off", "OFF")
	}
	// A dict literal: a later key wins.
	s.isOnMap = map[string]*bool{}
	s.isOnMap[on] = new(true)
	s.isOnMap[off] = new(false)
	s.isOnMap[payloadNone] = nil
	_, hasState := conf.GetStr("state_topic")
	s.optimistic = boolOr(conf, "optimistic", false) || !hasState
	s.Attr.AssumedState = s.optimistic
	s.cmd = s.newCommandTemplate(conf, "command_template")
	s.tpl = s.newValueTemplate(conf, "value_template", nil)
}

// stateReceived is _state_message_received.
func (s *mqttSwitch) stateReceived(msg receiveMessage) error {
	p, err := s.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if str, ok := p.(string); ok {
		if on, ok := s.isOnMap[str]; ok {
			s.AttrIsOn = on
		}
	}
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (s *mqttSwitch) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	s.addSubscription(out, "state_topic", s.stateReceived, func() any { return pyval.Ptr(s.AttrIsOn) })
	if len(out) == 0 {
		s.optimistic = true
	}
	return out
}

// subscribed is the rest of _subscribe_topics.
func (s *mqttSwitch) subscribed() {
	s.Mutate(func() {
		if !s.optimistic {
			return
		}
		if last := s.LastState(); last != nil {
			s.AttrIsOn = new(last.State == entity.StateOn)
		}
	})
}

// TurnOn is async_turn_on.
func (s *mqttSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error { return s.turn(ctx, true) }

// TurnOff is async_turn_off.
func (s *mqttSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error { return s.turn(ctx, false) }

func (s *mqttSwitch) turn(ctx context.Context, on bool) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	s.Mutate(func() { conf, cmd = s.conf, s.cmd })
	key := "payload_off"
	if on {
		key = "payload_on"
	}
	payload, err := cmd.render(must(conf.GetStr(key)))
	if err != nil {
		return err
	}
	if err := s.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload); err != nil {
		return err
	}
	var optimistic bool
	s.Mutate(func() {
		if optimistic = s.optimistic; optimistic {
			s.AttrIsOn = new(on)
		}
	})
	if optimistic {
		entity.WriteState(s)
	}
	return nil
}

// Available implements entity.Entity.
func (s *mqttSwitch) Available() bool { return s.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (s *mqttSwitch) PrepareToAddToHass(context.Context) error {
	s.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (s *mqttSwitch) AddedToHass(context.Context) error {
	s.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (s *mqttSwitch) WillRemoveFromHass(context.Context) { s.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (s *mqttSwitch) RemovedFromRegistry(ctx context.Context) { s.removedFromRegistry(ctx) }
