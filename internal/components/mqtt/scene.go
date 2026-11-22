package mqtt

// This file is HA's components/mqtt/scene.py.

import (
	"context"

	"github.com/gonzalop/hago/internal/components/scene"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// scenePlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) scenePlatform() (yaml, discovery schema.Validator) {
	fields := append(append(baseFields(),
		f(schema.Required("command_topic"), validPublishTopic),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(optional("payload_on"), str),
		f(def("retain", false), schema.Boolean),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttScene is MqttScene.
type mqttScene struct {
	scene.Entity
	mqttEntity
}

func newScene(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	s := &mqttScene{}
	s.init(s, m, scene.Domain, "MQTT Scene", conf, entry, disc, nil)
	return s
}

// setupFromConfig is MqttScene._setup_from_config.
func (s *mqttScene) setupFromConfig(*pyval.Dict) {}

// prepareSubscribeTopics is _prepare_subscribe_topics: a scene has no
// state topic.
func (s *mqttScene) prepareSubscribeTopics() map[string]subSpec { return nil }

// Activate is async_activate.
func (s *mqttScene) Activate(ctx context.Context, _ *pyval.Dict) error {
	var conf *pyval.Dict
	s.Mutate(func() { conf = s.conf })
	payload, ok := conf.GetStr("payload_on")
	if !ok {
		return pyval.Errorf("KeyError", "'payload_on'")
	}
	return s.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// Available implements entity.Entity.
func (s *mqttScene) Available() bool { return s.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (s *mqttScene) PrepareToAddToHass(context.Context) error {
	s.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (s *mqttScene) AddedToHass(ctx context.Context) error {
	if err := s.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	s.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (s *mqttScene) WillRemoveFromHass(context.Context) { s.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (s *mqttScene) RemovedFromRegistry(ctx context.Context) { s.removedFromRegistry(ctx) }
