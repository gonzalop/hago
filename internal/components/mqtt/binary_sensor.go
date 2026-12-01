package mqtt

// This file is HA's components/mqtt/binary_sensor.py.

import (
	"context"
	"fmt"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// binarySensor are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) binarySensor() (yaml, discovery schema.Validator) {
	fields := append(append(roFields(s.env), entityCommonFields(s.env, s.log)...),
		f(optional("device_class"), schema.Any(binarysensor.DeviceClassesSchema, schema.Literal(nil))),
		f(optional("expire_after"), schema.PositiveInt),
		f(def("force_update", false), schema.Boolean),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(optional("off_delay"), schema.PositiveInt),
		f(def("payload_off", "OFF"), str),
		f(def("payload_on", "ON"), str),
		f(optional("entity_category"), entityCategoryWithoutConfig),
	)
	yaml = schema.All(schema.NewDict(schema.PreventExtra, fields...).Validate, childDeviceHasUniqueID)
	discovery = schema.All(schema.NewDict(schema.RemoveExtra, fields...).Validate, childDeviceHasUniqueID)
	return yaml, discovery
}

// mqttBinarySensor is MqttBinarySensor.
type mqttBinarySensor struct {
	binarysensor.Entity
	entity.Restore
	mqttEntity

	expireAfter  *int64
	expired      *bool
	expireCancel func()
	delayCancel  func()
	tpl          *valueTemplate
}

func newBinarySensor(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	b := &mqttBinarySensor{}
	b.init(b, m, binarysensor.Domain, "MQTT Binary sensor", conf, entry, disc, nil)
	return b
}

// setupFromConfig is MqttBinarySensor._setup_from_config.
func (b *mqttBinarySensor) setupFromConfig(conf *pyval.Dict) {
	if b.expireCancel != nil {
		b.expireCancel()
		b.expireCancel = nil
	}
	if b.delayCancel != nil {
		b.delayCancel()
		b.delayCancel = nil
	}
	b.expireAfter, b.expired = nil, nil
	if v, ok := conf.GetStr("expire_after"); ok {
		n := v.(int64)
		b.expireAfter = &n
		if n != 0 {
			b.expired = new(true)
		}
	}
	b.Attr.ForceUpdate = entity.Set(conf.BoolOr("force_update", false))
	b.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
	b.tpl = &valueTemplate{m: b.m, e: &b.mqttEntity}
	if v, ok := conf.GetStr("value_template"); ok {
		b.tpl.t, _ = v.(*tmpl)
	}
}

func (b *mqttBinarySensor) expiring() bool { return b.expireAfter != nil && *b.expireAfter != 0 }

// stateReceived is _state_message_received; it runs with the attribute
// lock held.
func (b *mqttBinarySensor) stateReceived(msg receiveMessage) error {
	if b.expiring() {
		b.expired = new(false)
		if b.expireCancel != nil {
			b.expireCancel()
		}
		b.expireCancel = b.m.hass.CallLater(time.Duration(*b.expireAfter)*time.Second, b.valueExpired)
	}
	p, err := b.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload, isStr := p.(string)
	tplSrc := any(nil)
	if b.tpl.t != nil {
		tplSrc = b.tpl.t.src
	}
	stateTopic := getStr(b.conf, "state_topic", "")
	if isStr && trimSpace(payload) == "" {
		b.m.log.Debug(fmt.Sprintf("Empty template output for entity: %s with state topic: %s. Payload: '%s', with value template '%s'",
			b.EntityID(), stateTopic, pyval.Str(pyPayload(msg.Payload)), pyval.Str(tplSrc)))
		return nil
	}
	switch {
	case isStr && payload == getStr(b.conf, "payload_on", "ON"):
		b.AttrIsOn = new(true)
	case isStr && payload == getStr(b.conf, "payload_off", "OFF"):
		b.AttrIsOn = new(false)
	case isStr && payload == payloadNone:
		b.AttrIsOn = nil
	default:
		info := ""
		if tplSrc != nil {
			info = fmt.Sprintf(", template output: '%s', with value template '%s'", pyval.Str(pyPayload(p)), pyval.Str(tplSrc))
		}
		b.m.log.Info(fmt.Sprintf("No matching payload found for entity: %s with state topic: %s. Payload: '%s'%s",
			b.EntityID(), stateTopic, pyval.Str(pyPayload(msg.Payload)), info))
		return nil
	}
	if b.delayCancel != nil {
		b.delayCancel()
		b.delayCancel = nil
	}
	if v, ok := b.conf.GetStr("off_delay"); ok && b.AttrIsOn != nil && *b.AttrIsOn {
		b.delayCancel = b.m.hass.CallLater(time.Duration(v.(int64))*time.Second, b.offDelay)
	}
	return nil
}

// offDelay is _off_delay_listener.
func (b *mqttBinarySensor) offDelay(time.Time) {
	b.Mutate(func() {
		b.delayCancel = nil
		b.AttrIsOn = new(false)
	})
	entity.WriteState(b)
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (b *mqttBinarySensor) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	b.addSubscription(out, "state_topic", b.stateReceived, func() any {
		var on, exp any
		if b.AttrIsOn != nil {
			on = *b.AttrIsOn
		}
		if b.expired != nil {
			exp = *b.expired
		}
		return []any{on, exp}
	})
	return out
}

// valueExpired is _value_is_expired.
func (b *mqttBinarySensor) valueExpired(time.Time) {
	b.Mutate(func() {
		b.expireCancel = nil
		b.expired = new(true)
	})
	entity.WriteState(b)
}

// Available is MqttBinarySensor.available.
func (b *mqttBinarySensor) Available() bool {
	return b.available() && (b.expireAfter == nil || b.expired == nil || !*b.expired)
}

// PrepareToAddToHass implements entity.PreparingToAdd.
func (b *mqttBinarySensor) PrepareToAddToHass(context.Context) error {
	b.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (b *mqttBinarySensor) AddedToHass(ctx context.Context) error {
	if err := b.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	b.addedToHass()
	b.restoreExpiring()
	return nil
}

// restoreExpiring is MqttBinarySensor.mqtt_async_added_to_hass.
func (b *mqttBinarySensor) restoreExpiring() {
	last := b.LastState()
	if last == nil || last.State == entity.StateUnknown || last.State == entity.StateUnavailable {
		return
	}
	b.Mutate(func() {
		if !b.expiring() || b.expireCancel != nil {
			return
		}
		remain := last.LastChanged.Add(time.Duration(*b.expireAfter) * time.Second).Sub(b.m.hass.Now())
		if remain <= 0 {
			b.m.log.Debug("Skip state recovery after reload for " + b.EntityID())
			return
		}
		b.expired = new(false)
		b.AttrIsOn = new(last.State == entity.StateOn)
		b.expireCancel = b.m.hass.CallLater(remain, b.valueExpired)
		b.m.log.Debug(fmt.Sprintf("State recovered after reload for %s, remaining time before expiring %v", b.EntityID(), remain.Seconds()))
	})
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (b *mqttBinarySensor) WillRemoveFromHass(context.Context) {
	b.Mutate(func() {
		if b.expireCancel != nil {
			b.m.log.Debug("Clean up expire after trigger for " + b.EntityID())
			b.expireCancel()
			b.expireCancel = nil
			b.expired = new(false)
		}
		if b.delayCancel != nil {
			b.delayCancel()
			b.delayCancel = nil
		}
	})
	b.willRemove()
}

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (b *mqttBinarySensor) RemovedFromRegistry(ctx context.Context) { b.removedFromRegistry(ctx) }
