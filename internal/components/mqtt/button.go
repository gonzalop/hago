package mqtt

// This file is HA's components/mqtt/button.py.

import (
	"context"

	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// button are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) button() (yaml, discovery schema.Validator) {
	fields := append([]schema.Field{
		f(def("qos", int64(0)), validQoS),
		f(def("encoding", defaultEncoding), validEncoding),
		f(optional("group"), schema.All(schema.EnsureList, schema.ListOf(str))),
		f(optional("command_template"), templateV(s.env)),
		f(schema.Required("command_topic"), validPublishTopic),
		f(optional("device_class"), schema.Any(button.DeviceClassesSchema, schema.Literal(nil))),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_press", "PRESS"), str),
		f(def("retain", false), schema.Boolean),
	}, entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttButton is MqttButton.
type mqttButton struct {
	button.Entity
	mqttEntity

	cmd *commandTemplate
}

func newButton(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	b := &mqttButton{}
	b.init(b, m, button.Domain, "MQTT Button", conf, entry, disc, nil)
	return b
}

// setupFromConfig is MqttButton._setup_from_config.
func (b *mqttButton) setupFromConfig(conf *pyval.Dict) {
	b.cmd = b.newCommandTemplate(conf)
	b.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
}

// prepareSubscribeTopics is _prepare_subscribe_topics: a button has no
// state topic.
func (b *mqttButton) prepareSubscribeTopics() map[string]subSpec { return nil }

// Press is async_press.
func (b *mqttButton) Press(ctx context.Context) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	b.Mutate(func() { conf, cmd = b.conf, b.cmd })
	payload, err := cmd.render(must(conf.GetStr("payload_press")))
	if err != nil {
		return err
	}
	return b.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// PrepareToAddToHass implements entity.PreparingToAdd.
func (b *mqttButton) PrepareToAddToHass(context.Context) error {
	b.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (b *mqttButton) AddedToHass(ctx context.Context) error {
	if err := b.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	b.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (b *mqttButton) WillRemoveFromHass(context.Context) { b.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (b *mqttButton) RemovedFromRegistry(ctx context.Context) { b.removedFromRegistry(ctx) }
