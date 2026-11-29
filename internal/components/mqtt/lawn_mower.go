package mqtt

// This file is HA's components/mqtt/lawn_mower.py.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/lawnmower"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

var validLawnMowerActivities = []string{
	lawnmower.ActivityError,
	lawnmower.ActivityPaused,
	lawnmower.ActivityMowing,
	lawnmower.ActivityDocked,
	lawnmower.ActivityReturning,
	lawnmower.ActivityIdle,
}

var lawnMowerActivitiesList = func() *pyval.List {
	l := pyval.NewList()
	for _, a := range validLawnMowerActivities {
		l.Items = append(l.Items, a)
	}
	return l
}()

type lawnMowerOp struct {
	name     string
	topicKey string
	tplKey   string
	feature  int64
}

var lawnMowerOps = []lawnMowerOp{
	{"dock", "dock_command_topic", "dock_command_template", lawnmower.FeatureDock},
	{"pause", "pause_command_topic", "pause_command_template", lawnmower.FeaturePause},
	{"start_mowing", "start_mowing_command_topic", "start_mowing_command_template", lawnmower.FeatureStartMowing},
	{"stop", "stop_command_topic", "stop_command_template", lawnmower.FeatureStop},
}

// lawnMowerPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) lawnMowerPlatform() (yaml, discovery schema.Validator) {
	tpl := templateV(s.env)
	fields := append(append(baseFields(),
		f(optional("activity_value_template"), tpl),
		f(optional("activity_state_topic"), validSubscribeTopic),
		f(optional("dock_command_template"), tpl),
		f(optional("dock_command_topic"), validPublishTopic),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("optimistic", false), schema.Boolean),
		f(optional("pause_command_template"), tpl),
		f(optional("pause_command_topic"), validPublishTopic),
		f(def("retain", false), schema.Boolean),
		f(optional("start_mowing_command_template"), tpl),
		f(optional("start_mowing_command_topic"), validPublishTopic),
		f(optional("stop_command_template"), tpl),
		f(optional("stop_command_topic"), validPublishTopic),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttLawnMower is MqttLawnMower.
type mqttLawnMower struct {
	lawnmower.Entity
	entity.Restore
	mqttEntity

	tpl    *valueTemplate
	topics map[string]string
	cmd    map[string]*commandTemplate
}

func newLawnMower(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	l := &mqttLawnMower{}
	l.init(l, m, lawnmower.Domain, "MQTT Lawn Mower", conf, entry, disc, nil)
	return l
}

// setupFromConfig is MqttLawnMower._setup_from_config.
func (l *mqttLawnMower) setupFromConfig(conf *pyval.Dict) {
	l.Attr.AssumedState = boolOr(conf, "optimistic", false)
	l.tpl = l.newValueTemplate(conf, "activity_value_template", nil)

	var sf int64
	l.topics = map[string]string{}
	l.cmd = map[string]*commandTemplate{}
	for _, op := range lawnMowerOps {
		if t, ok := conf.GetStr(op.topicKey); ok && t != nil {
			l.topics[op.name] = pyval.Str(t)
			sf |= op.feature
		}
		l.cmd[op.name] = l.newCommandTemplate(conf, op.tplKey)
	}
	l.Attr.SupportedFeatures = &sf
}

// messageReceived is _message_received.
func (l *mqttLawnMower) messageReceived(msg receiveMessage) error {
	p, err := l.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyval.Str(pyPayload(p))
	if payload == "" {
		l.m.log.Debug(fmt.Sprintf("Invalid empty activity payload from topic %s, for entity %s",
			msg.Topic, l.EntityID()))
		return nil
	}
	if strings.ToLower(payload) == "none" {
		l.AttrActivity = nil
		return nil
	}
	if !slices.Contains(validLawnMowerActivities, payload) {
		l.m.log.Error(fmt.Sprintf("Invalid activity for %s: '%s' (valid activities: %s)",
			l.EntityID(), payload, pyval.Repr(lawnMowerActivitiesList)))
		return nil
	}
	l.AttrActivity = &payload
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (l *mqttLawnMower) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	l.addSubscription(out, "activity_state_topic", l.messageReceived, func() any { return pyval.Ptr(l.AttrActivity) })
	if len(out) == 0 {
		l.Attr.AssumedState = true
	}
	return out
}

// subscribed is the rest of _subscribe_topics (restoring last activity in optimistic mode).
func (l *mqttLawnMower) subscribed() {
	l.Mutate(func() {
		if !l.Attr.AssumedState {
			return
		}
		if last := l.LastState(); last != nil && slices.Contains(validLawnMowerActivities, last.State) {
			st := last.State
			l.AttrActivity = &st
		}
	})
}

func (l *mqttLawnMower) operate(ctx context.Context, option, activity string) error {
	var cmd *commandTemplate
	var topic string
	var assumed bool
	l.Mutate(func() {
		cmd = l.cmd[option]
		topic = l.topics[option]
		assumed = l.Attr.AssumedState
	})
	payload, err := cmd.render(option)
	if err != nil {
		return err
	}
	if assumed {
		l.Mutate(func() { l.AttrActivity = &activity })
		entity.WriteState(l)
	}
	return l.publishWithConfig(ctx, topic, payload)
}

// StartMowing is async_start_mowing.
func (l *mqttLawnMower) StartMowing(ctx context.Context) error {
	return l.operate(ctx, "start_mowing", lawnmower.ActivityMowing)
}

// Dock is async_dock.
func (l *mqttLawnMower) Dock(ctx context.Context) error {
	return l.operate(ctx, "dock", lawnmower.ActivityDocked)
}

// Pause is async_pause.
func (l *mqttLawnMower) Pause(ctx context.Context) error {
	return l.operate(ctx, "pause", lawnmower.ActivityPaused)
}

// Stop is async_stop.
func (l *mqttLawnMower) Stop(ctx context.Context) error {
	return l.operate(ctx, "stop", lawnmower.ActivityIdle)
}

// Available implements entity.Entity.
func (l *mqttLawnMower) Available() bool { return l.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (l *mqttLawnMower) PrepareToAddToHass(context.Context) error {
	l.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (l *mqttLawnMower) AddedToHass(context.Context) error {
	l.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (l *mqttLawnMower) WillRemoveFromHass(context.Context) { l.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (l *mqttLawnMower) RemovedFromRegistry(ctx context.Context) { l.removedFromRegistry(ctx) }
