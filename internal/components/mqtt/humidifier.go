package mqtt

// This file is HA's components/mqtt/humidifier.py.

import (
	"context"
	"fmt"
	"slices"

	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// humidifierBlocked is MQTT_HUMIDIFIER_ATTRIBUTES_BLOCKED.
var humidifierBlocked = []string{
	humidifier.AttrHumidity,
	humidifier.AttrMaxHumidity,
	humidifier.AttrMinHumidity,
	humidifier.AttrMode,
	humidifier.AttrAvailableModes,
}

var validHumidifierActions = []string{
	humidifier.ActionHumidifying,
	humidifier.ActionDrying,
	humidifier.ActionIdle,
	humidifier.ActionOff,
}

// humidifierPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) humidifierPlatform() (yaml, discovery schema.Validator) {
	tpl := templateV(s.env)
	fields := append(append(rwFields(),
		f(optional("action_template"), tpl),
		f(optional("action_topic"), validSubscribeTopic),
		f(schema.Inclusive("modes", "available_modes").WithDefault(pyval.NewList()), schema.EnsureList),
		f(schema.Inclusive("mode_command_topic", "available_modes"), validPublishTopic),
		f(optional("command_template"), tpl),
		f(optional("current_humidity_template"), tpl),
		f(optional("current_humidity_topic"), validSubscribeTopic),
		f(def("device_class", humidifier.DeviceClassHumidifier),
			schema.In(
				pyval.StrEnum{Class: "HumidifierDeviceClass", Name: "HUMIDIFIER", Value: humidifier.DeviceClassHumidifier},
				pyval.StrEnum{Class: "HumidifierDeviceClass", Name: "DEHUMIDIFIER", Value: humidifier.DeviceClassDehumidifier},
				nil,
			)),
		f(optional("mode_command_template"), tpl),
		f(optional("mode_state_topic"), validSubscribeTopic),
		f(optional("mode_state_template"), tpl),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_off", "OFF"), str),
		f(def("payload_on", "ON"), str),
		f(optional("state_value_template"), tpl),
		f(schema.Required("target_humidity_command_topic"), validPublishTopic),
		f(optional("target_humidity_command_template"), tpl),
		f(def("max_humidity", int64(humidifier.DefaultMaxHumidity)), schema.PositiveFloat),
		f(def("min_humidity", int64(humidifier.DefaultMinHumidity)), schema.PositiveFloat),
		f(optional("target_humidity_state_template"), tpl),
		f(optional("target_humidity_state_topic"), validSubscribeTopic),
		f(def("payload_reset_humidity", payloadNone), str),
		f(def("payload_reset_mode", payloadNone), str),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validHumidityRange, validHumidifierModeConfig)
}

// validHumidifierModeConfig is valid_mode_configuration.
func validHumidifierModeConfig(v any) (any, error) {
	conf := v.(*pyval.Dict)
	if in, _ := pyval.Contains(must(conf.GetStr("modes")), must(conf.GetStr("payload_reset_mode"))); in {
		return nil, schema.Errorf("modes must not contain payload_reset_mode")
	}
	return conf, nil
}

// mqttHumidifier is MqttHumidifier.
type mqttHumidifier struct {
	humidifier.Entity
	mqttEntity

	optimistic, optHumidity, optMode                                bool
	cmdState, cmdHumidity, cmdMode                                  *commandTemplate
	tplState, tplAction, tplCurHumidity, tplTargetHumidity, tplMode *valueTemplate
}

func newHumidifier(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	h := &mqttHumidifier{}
	h.init(h, m, humidifier.Domain, "MQTT Humidifier", conf, entry, disc, humidifierBlocked)
	return h
}

// setupFromConfig is MqttHumidifier._setup_from_config.
func (h *mqttHumidifier) setupFromConfig(conf *pyval.Dict) {
	if dc, ok := conf.GetStr("device_class"); ok && dc != nil {
		s := pyval.Str(dc)
		h.Attr.DeviceClass = entity.Set(&s)
	} else {
		h.Attr.DeviceClass = entity.Set[*string](nil)
	}
	h.AttrMinHumidity = must(conf.GetStr("min_humidity"))
	h.AttrMaxHumidity = must(conf.GetStr("max_humidity"))

	modes := []string{}
	if hasKey(conf, "mode_command_topic") && hasKey(conf, "modes") {
		items, _ := pyval.ToSlice(must(conf.GetStr("modes")))
		for _, it := range items {
			modes = append(modes, pyval.Str(it))
		}
	}
	h.AttrAvailableModes = modes
	if len(modes) > 0 {
		sf := humidifier.FeatureModes
		h.Attr.SupportedFeatures = &sf
	}
	if hasKey(conf, "mode_state_topic") {
		h.AttrMode = nil
	}

	optimistic := boolOr(conf, "optimistic", false)
	h.optimistic = optimistic || !hasKey(conf, "state_topic")
	h.Attr.AssumedState = h.optimistic
	h.optHumidity = optimistic || !hasKey(conf, "target_humidity_state_topic")
	h.optMode = optimistic || !hasKey(conf, "mode_state_topic")

	h.cmdState = h.newCommandTemplate(conf, "command_template")
	h.cmdHumidity = h.newCommandTemplate(conf, "target_humidity_command_template")
	h.cmdMode = h.newCommandTemplate(conf, "mode_command_template")

	h.tplAction = h.newValueTemplate(conf, "action_template", nil)
	h.tplCurHumidity = h.newValueTemplate(conf, "current_humidity_template", nil)
	h.tplState = h.newValueTemplate(conf, "state_value_template", nil)
	h.tplTargetHumidity = h.newValueTemplate(conf, "target_humidity_state_template", nil)
	h.tplMode = h.newValueTemplate(conf, "mode_state_template", nil)
}

func (h *mqttHumidifier) stateReceived(msg receiveMessage) error {
	p, err := h.tplState.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) {
		h.m.log.Debug(fmt.Sprintf("Ignoring empty state from '%s'", msg.Topic))
		return nil
	}
	switch {
	case pyval.Equal(p, getStr(h.conf, "payload_on", "ON")):
		h.AttrIsOn = new(true)
	case pyval.Equal(p, getStr(h.conf, "payload_off", "OFF")):
		h.AttrIsOn = new(false)
	case pyval.Equal(p, payloadNone):
		h.AttrIsOn = nil
	}
	return nil
}

func (h *mqttHumidifier) actionReceived(msg receiveMessage) error {
	p, err := h.tplAction.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) || pyval.Equal(p, payloadNone) {
		h.m.log.Debug(fmt.Sprintf("Ignoring empty action from '%s'", msg.Topic))
		return nil
	}
	a := pyval.Str(p)
	if !slices.Contains(validHumidifierActions, a) {
		h.m.log.Error(fmt.Sprintf("'%s' received on topic %s. '%s' is not a valid action",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, a))
		return nil
	}
	h.AttrAction = &a
	return nil
}

func (h *mqttHumidifier) currentHumidityReceived(msg receiveMessage) error {
	p, err := h.tplCurHumidity.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if pyval.Equal(p, getStr(h.conf, "payload_reset_humidity", payloadNone)) {
		h.AttrCurrentHumidity = nil
		return nil
	}
	if !pyval.Truthy(p) {
		h.m.log.Debug(fmt.Sprintf("Ignoring empty current humidity from '%s'", msg.Topic))
		return nil
	}
	warn := func() error {
		h.m.log.Warn(fmt.Sprintf("'%s' received on topic %s. '%s' is not a valid humidity",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, pyval.Str(p)))
		return nil
	}
	f, err := pyval.PyFloat(p)
	if err != nil {
		return warn()
	}
	n, err := pyRound(f)
	if err != nil || n < 0 || n > 100 {
		return warn()
	}
	h.AttrCurrentHumidity = n
	return nil
}

func (h *mqttHumidifier) targetHumidityReceived(msg receiveMessage) error {
	p, err := h.tplTargetHumidity.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) {
		h.m.log.Debug(fmt.Sprintf("Ignoring empty target humidity from '%s'", msg.Topic))
		return nil
	}
	if pyval.Equal(p, getStr(h.conf, "payload_reset_humidity", payloadNone)) {
		h.AttrTargetHumidity = nil
		return nil
	}
	warn := func() error {
		h.m.log.Warn(fmt.Sprintf("'%s' received on topic %s. '%s' is not a valid target humidity",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, pyval.Str(p)))
		return nil
	}
	f, err := pyval.PyFloat(p)
	if err != nil {
		return warn()
	}
	n, err := pyRound(f)
	if err != nil {
		return warn()
	}
	lo, hi := cfgFloat(h.conf, "min_humidity"), cfgFloat(h.conf, "max_humidity")
	if float64(n) < lo || float64(n) > hi {
		return warn()
	}
	h.AttrTargetHumidity = n
	return nil
}

func (h *mqttHumidifier) modeReceived(msg receiveMessage) error {
	p, err := h.tplMode.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	mode := pyval.Str(p)
	if mode == getStr(h.conf, "payload_reset_mode", payloadNone) {
		h.AttrMode = nil
		return nil
	}
	if mode == "" {
		h.m.log.Debug(fmt.Sprintf("Ignoring empty mode from '%s'", msg.Topic))
		return nil
	}
	if len(h.AttrAvailableModes) == 0 || !slices.Contains(h.AttrAvailableModes, mode) {
		h.m.log.Warn(fmt.Sprintf("'%s' received on topic %s. '%s' is not a valid mode",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, mode))
		return nil
	}
	h.AttrMode = &mode
	return nil
}

func (h *mqttHumidifier) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	h.addSubscription(out, "state_topic", h.stateReceived, func() any { return pyval.Ptr(h.AttrIsOn) })
	h.addSubscription(out, "action_topic", h.actionReceived, func() any { return pyval.Ptr(h.AttrAction) })
	h.addSubscription(out, "current_humidity_topic", h.currentHumidityReceived, func() any { return h.AttrCurrentHumidity })
	h.addSubscription(out, "target_humidity_state_topic", h.targetHumidityReceived, func() any { return h.AttrTargetHumidity })
	h.addSubscription(out, "mode_state_topic", h.modeReceived, func() any { return pyval.Ptr(h.AttrMode) })
	return out
}

func (h *mqttHumidifier) subscribed() {}

func (h *mqttHumidifier) publish(ctx context.Context, topicKey string, cmd *commandTemplate, value any) error {
	var conf *pyval.Dict
	h.Mutate(func() { conf = h.conf })
	payload, err := cmd.render(value)
	if err != nil {
		return err
	}
	return h.publishWithConfig(ctx, getStr(conf, topicKey, ""), payload)
}

func (h *mqttHumidifier) optimisticWrite(flag bool, set func()) {
	if !flag {
		return
	}
	h.Mutate(set)
	entity.WriteState(h)
}

// TurnOn is async_turn_on.
func (h *mqttHumidifier) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	var opt bool
	h.Mutate(func() { conf, cmd, opt = h.conf, h.cmdState, h.optimistic })
	if err := h.publish(ctx, "command_topic", cmd, getStr(conf, "payload_on", "ON")); err != nil {
		return err
	}
	h.optimisticWrite(opt, func() { h.AttrIsOn = new(true) })
	return nil
}

// TurnOff is async_turn_off.
func (h *mqttHumidifier) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	var opt bool
	h.Mutate(func() { conf, cmd, opt = h.conf, h.cmdState, h.optimistic })
	if err := h.publish(ctx, "command_topic", cmd, getStr(conf, "payload_off", "OFF")); err != nil {
		return err
	}
	h.optimisticWrite(opt, func() { h.AttrIsOn = new(false) })
	return nil
}

// SetHumidity is async_set_humidity.
func (h *mqttHumidifier) SetHumidity(ctx context.Context, humidity int64) error {
	var cmd *commandTemplate
	var opt bool
	h.Mutate(func() { cmd, opt = h.cmdHumidity, h.optHumidity })
	if err := h.publish(ctx, "target_humidity_command_topic", cmd, humidity); err != nil {
		return err
	}
	h.optimisticWrite(opt, func() { h.AttrTargetHumidity = humidity })
	return nil
}

// SetMode is async_set_mode.
func (h *mqttHumidifier) SetMode(ctx context.Context, mode string) error {
	var modes []string
	var cmd *commandTemplate
	var opt bool
	h.Mutate(func() { modes, cmd, opt = h.AttrAvailableModes, h.cmdMode, h.optMode })
	if len(modes) == 0 || !slices.Contains(modes, mode) {
		h.m.log.Warn(fmt.Sprintf("'%s'is not a valid mode", mode))
		return nil
	}
	if err := h.publish(ctx, "mode_command_topic", cmd, mode); err != nil {
		return err
	}
	h.optimisticWrite(opt, func() { h.AttrMode = &mode })
	return nil
}

// Available implements entity.Entity.
func (h *mqttHumidifier) Available() bool { return h.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (h *mqttHumidifier) PrepareToAddToHass(context.Context) error {
	h.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (h *mqttHumidifier) AddedToHass(context.Context) error {
	h.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (h *mqttHumidifier) WillRemoveFromHass(context.Context) { h.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (h *mqttHumidifier) RemovedFromRegistry(ctx context.Context) { h.removedFromRegistry(ctx) }
