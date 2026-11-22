package mqtt

// This file is HA's components/mqtt/datetime.py.

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/datetime"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// datetimePlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) datetimePlatform() (yaml, discovery schema.Validator) {
	return platformSchemas(s.dateTimeFields(f(optional("timezone"), schema.Str)))
}

// mqttDateTime is MqttDateTime.
type mqttDateTime struct {
	datetime.Entity
	mqttEntity

	optimistic bool
	cmd        *commandTemplate
	tpl        *valueTemplate
	zone       *pyval.TZInfo // _zone_info
}

func newDateTime(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	d := &mqttDateTime{}
	d.AttrNativeValue = entity.Set[*pyval.DateTime](nil)
	d.init(d, m, datetime.Domain, "MQTT Date/Time", conf, entry, disc, nil)
	return d
}

// setupFromConfig is MqttDateTime._setup_from_config.
func (d *mqttDateTime) setupFromConfig(conf *pyval.Dict) {
	d.cmd = d.newCommandTemplate(conf, "command_template")
	d.tpl = d.newValueTemplate(conf, "value_template", nil)
	_, hasState := conf.GetStr("state_topic")
	d.optimistic = boolOr(conf, "optimistic", false) || !hasState
	d.Attr.AssumedState = d.optimistic
}

// finishUpdateConfig is _async_finish_update_config: the configured time
// zone, if valid.
func (d *mqttDateTime) finishUpdateConfig() {
	var key string
	d.Mutate(func() { key = getStr(d.conf, "timezone", ""); d.zone = nil })
	if key == "" {
		return
	}
	z, err := pyval.ZoneInfo(key)
	if err != nil {
		d.m.log.Warn(fmt.Sprintf("Ignoring invalid timezone identifier for entity %s, got '%s'", d.EntityID(), key))
		return
	}
	d.Mutate(func() { d.zone = z })
}

// stateReceived is _handle_state_message_received.
func (d *mqttDateTime) stateReceived(msg receiveMessage) error {
	payload, ok, err := d.dateTimeReceived(d.tpl, msg, func() { d.AttrNativeValue = entity.Set[*pyval.DateTime](nil) })
	if !ok {
		return err
	}
	value, ok := d.parseDateutil(payload)
	if !ok {
		d.invalidExpression("date/time", msg)
		return nil
	}
	switch {
	case d.zone != nil && value.Naive():
		value = pyval.NewDateTime(value.Wall(), d.zone).AsTimezone(pyval.UTC)
	case d.zone != nil:
		d.m.log.Warn(fmt.Sprintf("Date/time expression on topic %s for entity %s was not expected to have timezone info, as this is configured explicitly, got %s",
			msg.Topic, d.EntityID(), pyval.Str(pyPayload(msg.Payload))))
		return nil
	case value.Naive():
		d.m.log.Warn(fmt.Sprintf("Date/time expression without required timezone info received on topic %s for entity %s, got %s",
			msg.Topic, d.EntityID(), pyval.Str(pyPayload(msg.Payload))))
		return nil
	}
	d.AttrNativeValue = entity.Set(&value)
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (d *mqttDateTime) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	d.addSubscription(out, "state_topic", d.stateReceived, func() any {
		if v, _ := d.AttrNativeValue.Get(); v != nil {
			return *v
		}
		return nil
	})
	return out
}

// SetValue is async_set_value.
func (d *mqttDateTime) SetValue(ctx context.Context, value pyval.DateTime) error {
	var cmd *commandTemplate
	d.Mutate(func() { cmd = d.cmd })
	if err := d.publishValue(ctx, cmd, value.IsoFormat("T"), value); err != nil {
		return err
	}
	var optimistic bool
	d.Mutate(func() {
		if optimistic = d.optimistic; optimistic {
			d.AttrNativeValue = entity.Set(&value)
		}
	})
	if optimistic {
		entity.WriteState(d)
	}
	return nil
}

// Available implements entity.Entity.
func (d *mqttDateTime) Available() bool { return d.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (d *mqttDateTime) PrepareToAddToHass(context.Context) error {
	d.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (d *mqttDateTime) AddedToHass(ctx context.Context) error {
	if err := d.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	d.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (d *mqttDateTime) WillRemoveFromHass(context.Context) { d.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (d *mqttDateTime) RemovedFromRegistry(ctx context.Context) { d.removedFromRegistry(ctx) }
