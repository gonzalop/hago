package mqtt

// This file is HA's components/mqtt/time.py.

import (
	"context"

	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// timePlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) timePlatform() (yaml, discovery schema.Validator) {
	return platformSchemas(s.dateTimeFields())
}

// mqttTime is MqttTimeEntity.
type mqttTime struct {
	timecomp.Entity
	mqttEntity

	optimistic bool
	cmd        *commandTemplate
	tpl        *valueTemplate
}

func newTimeEntity(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	t := &mqttTime{}
	t.init(t, m, timecomp.Domain, "MQTT Time", conf, entry, disc, nil)
	return t
}

// setupFromConfig is MqttTimeEntity._setup_from_config.
func (t *mqttTime) setupFromConfig(conf *pyval.Dict) {
	t.cmd = t.newCommandTemplate(conf, "command_template")
	t.tpl = t.newValueTemplate(conf, "value_template", nil)
	_, hasState := conf.GetStr("state_topic")
	t.optimistic = boolOr(conf, "optimistic", false) || !hasState
	t.Attr.AssumedState = t.optimistic
}

// stateReceived is _handle_state_message_received.
func (t *mqttTime) stateReceived(msg receiveMessage) error {
	payload, ok, err := t.dateTimeReceived(t.tpl, msg, func() { t.AttrNativeValue = nil })
	if !ok {
		return err
	}
	dt, ok := t.parseDateutil(payload)
	if !ok {
		t.invalidExpression("time", msg)
		return nil
	}
	w := dt.Wall()
	t.AttrNativeValue = &pyval.Time{Hour: w.Hour(), Minute: w.Minute(), Second: w.Second(), Micro: w.Nanosecond() / 1000}
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (t *mqttTime) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	t.addSubscription(out, "state_topic", t.stateReceived, func() any {
		if v := t.AttrNativeValue; v != nil {
			return *v
		}
		return nil
	})
	return out
}

// SetValue is async_set_value.
func (t *mqttTime) SetValue(ctx context.Context, value pyval.Time) error {
	var cmd *commandTemplate
	t.Mutate(func() { cmd = t.cmd })
	if err := t.publishValue(ctx, cmd, value.PyStr(), value); err != nil {
		return err
	}
	var optimistic bool
	t.Mutate(func() {
		if optimistic = t.optimistic; optimistic {
			t.AttrNativeValue = &value
		}
	})
	if optimistic {
		entity.WriteState(t)
	}
	return nil
}

// Available implements entity.Entity.
func (t *mqttTime) Available() bool { return t.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (t *mqttTime) PrepareToAddToHass(context.Context) error {
	t.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (t *mqttTime) AddedToHass(context.Context) error {
	t.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (t *mqttTime) WillRemoveFromHass(context.Context) { t.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (t *mqttTime) RemovedFromRegistry(ctx context.Context) { t.removedFromRegistry(ctx) }
