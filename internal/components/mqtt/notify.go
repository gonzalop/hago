package mqtt

// This file is HA's components/mqtt/notify.py.

import (
	"context"

	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// notifyPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) notifyPlatform() (yaml, discovery schema.Validator) {
	fields := append(append(baseFields(),
		f(optional("command_template"), templateV(s.env)),
		f(schema.Required("command_topic"), validPublishTopic),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("retain", false), schema.Boolean),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttNotify is MqttNotify.
type mqttNotify struct {
	notify.Entity
	mqttEntity

	cmd *commandTemplate
}

func newNotify(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	n := &mqttNotify{}
	n.init(n, m, notify.Domain, "MQTT notify", conf, entry, disc, nil)
	return n
}

// setupFromConfig is MqttNotify._setup_from_config.
func (n *mqttNotify) setupFromConfig(conf *pyval.Dict) {
	n.cmd = n.newCommandTemplate(conf, "command_template")
}

// prepareSubscribeTopics is _prepare_subscribe_topics: a notify entity has
// no state topic.
func (n *mqttNotify) prepareSubscribeTopics() map[string]subSpec { return nil }

// SendMessage is async_send_message.
func (n *mqttNotify) SendMessage(ctx context.Context, message string, _ *string) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	n.Mutate(func() { conf, cmd = n.conf, n.cmd })
	payload, err := cmd.render(message)
	if err != nil {
		return err
	}
	return n.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// Available implements entity.Entity.
func (n *mqttNotify) Available() bool { return n.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (n *mqttNotify) PrepareToAddToHass(context.Context) error {
	n.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (n *mqttNotify) AddedToHass(ctx context.Context) error {
	if err := n.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	n.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (n *mqttNotify) WillRemoveFromHass(context.Context) { n.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (n *mqttNotify) RemovedFromRegistry(ctx context.Context) { n.removedFromRegistry(ctx) }
