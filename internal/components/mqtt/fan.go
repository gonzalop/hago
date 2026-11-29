package mqtt

// This file is HA's components/mqtt/fan.py.

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// fanBlocked is MQTT_FAN_ATTRIBUTES_BLOCKED.
var fanBlocked = []string{fan.AttrDirection, fan.AttrOscillating, fan.AttrPercentageStep, fan.AttrPercentage,
	fan.AttrPresetMode, fan.AttrPresetModes}

// fan are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) fan() (yaml, discovery schema.Validator) {
	tpl := templateV(s.env)
	fields := append(append(rwFields(),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(optional("command_template"), tpl),
		f(optional("direction_command_topic"), validPublishTopic),
		f(optional("direction_command_template"), tpl),
		f(optional("direction_state_topic"), validSubscribeTopic),
		f(optional("direction_value_template"), tpl),
		f(optional("oscillation_command_topic"), validPublishTopic),
		f(optional("oscillation_command_template"), tpl),
		f(optional("oscillation_state_topic"), validSubscribeTopic),
		f(optional("oscillation_value_template"), tpl),
		f(optional("percentage_command_topic"), validPublishTopic),
		f(optional("percentage_command_template"), tpl),
		f(optional("percentage_state_topic"), validSubscribeTopic),
		f(optional("percentage_value_template"), tpl),
		f(schema.Inclusive("preset_mode_command_topic", "preset_modes"), validPublishTopic),
		f(schema.Inclusive("preset_modes", "preset_modes").WithDefault(pyval.NewList()), schema.EnsureList),
		f(optional("preset_mode_command_template"), tpl),
		f(optional("preset_mode_state_topic"), validSubscribeTopic),
		f(optional("preset_mode_value_template"), tpl),
		f(def("speed_range_min", int64(1)), schema.PositiveInt),
		f(def("speed_range_max", int64(100)), schema.PositiveInt),
		f(def("payload_reset_percentage", payloadNone), str),
		f(def("payload_reset_preset_mode", payloadNone), str),
		f(def("payload_off", "OFF"), str),
		f(def("payload_on", "ON"), str),
		f(def("payload_oscillation_off", "oscillate_off"), str),
		f(def("payload_oscillation_on", "oscillate_on"), str),
		f(optional("state_value_template"), tpl),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validSpeedRange, validPresetModeConfig)
}

// validSpeedRange is valid_speed_range_configuration.
func validSpeedRange(v any) (any, error) {
	conf := v.(*pyval.Dict)
	lo, hi := cfgInt(conf, "speed_range_min"), cfgInt(conf, "speed_range_max")
	if lo == 0 {
		return nil, schema.Errorf("speed_range_min must be > 0")
	}
	if lo >= hi {
		return nil, schema.Errorf("speed_range_max must be > speed_range_min")
	}
	return conf, nil
}

// validPresetModeConfig is valid_preset_mode_configuration.
func validPresetModeConfig(v any) (any, error) {
	conf := v.(*pyval.Dict)
	if in, _ := pyval.Contains(must(conf.GetStr("preset_modes")), must(conf.GetStr("payload_reset_preset_mode"))); in {
		return nil, schema.Errorf("preset_modes must not contain payload_reset_preset_mode")
	}
	return conf, nil
}

// mqttFan is MqttFan.
type mqttFan struct {
	fan.Entity
	mqttEntity

	speedRange                               [2]float64
	optimistic, optDirection, optOscillation bool
	optPercentage, optPresetMode             bool
	cmdState, cmdDirection, cmdPercentage    *commandTemplate
	cmdPresetMode, cmdOscillation            *commandTemplate
	tplState, tplDirection, tplPercentage    *valueTemplate
	tplPresetMode, tplOscillation            *valueTemplate
}

func newFan(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	e := &mqttFan{}
	e.init(e, m, fan.Domain, "MQTT Fan", conf, entry, disc, fanBlocked)
	return e
}

// setupFromConfig is MqttFan._setup_from_config.
func (e *mqttFan) setupFromConfig(conf *pyval.Dict) {
	e.speedRange = [2]float64{float64(cfgInt(conf, "speed_range_min")), float64(cfgInt(conf, "speed_range_max"))}
	hasPct, hasPreset := hasKey(conf, "percentage_command_topic"), hasKey(conf, "preset_mode_command_topic")
	e.AttrPresetModes = []string{}
	if hasPreset {
		items, _ := pyval.ToSlice(must(conf.GetStr("preset_modes")))
		for _, it := range items {
			e.AttrPresetModes = append(e.AttrPresetModes, pyval.Str(it))
		}
	}
	e.AttrSpeedCount = 100
	if hasPct {
		e.AttrSpeedCount = min(int64(color.StatesInRange(e.speedRange)), 100)
	}
	optimistic := boolOr(conf, "optimistic", false)
	e.optimistic = optimistic || !hasKey(conf, "state_topic")
	e.Attr.AssumedState = e.optimistic
	e.optDirection = optimistic || !hasKey(conf, "direction_state_topic")
	e.optOscillation = optimistic || !hasKey(conf, "oscillation_state_topic")
	e.optPercentage = optimistic || !hasKey(conf, "percentage_state_topic")
	e.optPresetMode = optimistic || !hasKey(conf, "preset_mode_state_topic")

	sf := fan.FeatureTurnOff | fan.FeatureTurnOn
	if hasKey(conf, "oscillation_command_topic") {
		sf |= fan.FeatureOscillate
	}
	if hasKey(conf, "direction_command_topic") {
		sf |= fan.FeatureDirection
	}
	if hasPct {
		sf |= fan.FeatureSetSpeed
	}
	if hasPreset {
		sf |= fan.FeaturePresetMode
	}
	e.Attr.SupportedFeatures = &sf

	e.cmdState = e.newCommandTemplate(conf, "command_template")
	e.cmdDirection = e.newCommandTemplate(conf, "direction_command_template")
	e.cmdPercentage = e.newCommandTemplate(conf, "percentage_command_template")
	e.cmdPresetMode = e.newCommandTemplate(conf, "preset_mode_command_template")
	e.cmdOscillation = e.newCommandTemplate(conf, "oscillation_command_template")
	e.tplState = e.newValueTemplate(conf, "state_value_template", nil)
	e.tplDirection = e.newValueTemplate(conf, "direction_value_template", nil)
	e.tplPercentage = e.newValueTemplate(conf, "percentage_value_template", nil)
	e.tplPresetMode = e.newValueTemplate(conf, "preset_mode_value_template", nil)
	e.tplOscillation = e.newValueTemplate(conf, "oscillation_value_template", nil)
}

// IsOn is MqttFan.is_on: the received state, not FanEntity's percentage
// rule.
func (e *mqttFan) IsOn() *bool { return e.AttrIsOn }

// stateReceived is _state_received.
func (e *mqttFan) stateReceived(msg receiveMessage) error {
	p, err := e.tplState.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) {
		e.m.log.Debug(fmt.Sprintf("Ignoring empty state from '%s'", msg.Topic))
		return nil
	}
	switch {
	case pyval.Equal(p, getStr(e.conf, "payload_on", "ON")):
		e.AttrIsOn = new(true)
	case pyval.Equal(p, getStr(e.conf, "payload_off", "OFF")):
		e.AttrIsOn = new(false)
	case pyval.Equal(p, payloadNone):
		e.AttrIsOn = nil
	}
	return nil
}

// percentageReceived is _percentage_received.
func (e *mqttFan) percentageReceived(msg receiveMessage) error {
	p, err := e.tplPercentage.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) {
		e.m.log.Debug(fmt.Sprintf("Ignoring empty speed from '%s'", msg.Topic))
		return nil
	}
	if pyval.Equal(p, getStr(e.conf, "payload_reset_percentage", payloadNone)) {
		e.AttrPercentage = nil
		return nil
	}
	invalid := func() error {
		e.m.log.Warn(fmt.Sprintf("'%s' received on topic %s. '%s' is not a valid speed within the speed range",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, pyval.Str(p)))
		return nil
	}
	n, err := pyInt(p)
	if err != nil {
		if pe, ok := err.(*pyval.Error); ok && pe.Kind == "ValueError" {
			return invalid()
		}
		return err
	}
	pct := int64(color.ScaleRangedValueToIntRange(e.speedRange, [2]float64{1, 100}, float64(n)))
	if pct < 0 || pct > 100 {
		return invalid()
	}
	e.AttrPercentage = &pct
	return nil
}

// presetModeReceived is _preset_mode_received.
func (e *mqttFan) presetModeReceived(msg receiveMessage) error {
	p, err := e.tplPresetMode.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	mode := pyval.Str(p)
	if mode == getStr(e.conf, "payload_reset_preset_mode", payloadNone) {
		e.AttrPresetMode = nil
		return nil
	}
	if mode == "" {
		e.m.log.Debug(fmt.Sprintf("Ignoring empty preset_mode from '%s'", msg.Topic))
		return nil
	}
	if !slices.Contains(e.PresetModes(), mode) {
		e.m.log.Warn(fmt.Sprintf("'%s' received on topic %s. '%s' is not a valid preset mode",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, mode))
		return nil
	}
	e.AttrPresetMode = &mode
	return nil
}

// oscillationReceived is _oscillation_received.
func (e *mqttFan) oscillationReceived(msg receiveMessage) error {
	p, err := e.tplOscillation.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) {
		e.m.log.Debug(fmt.Sprintf("Ignoring empty oscillation from '%s'", msg.Topic))
		return nil
	}
	switch {
	case pyval.Equal(p, getStr(e.conf, "payload_oscillation_on", "oscillate_on")):
		e.AttrOscillating = new(true)
	case pyval.Equal(p, getStr(e.conf, "payload_oscillation_off", "oscillate_off")):
		e.AttrOscillating = new(false)
	}
	return nil
}

// directionReceived is _direction_received.
func (e *mqttFan) directionReceived(msg receiveMessage) error {
	p, err := e.tplDirection.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) {
		e.m.log.Debug(fmt.Sprintf("Ignoring empty direction from '%s'", msg.Topic))
		return nil
	}
	d := pyval.Str(p)
	e.AttrCurrentDirection = &d
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (e *mqttFan) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	e.addSubscription(out, "state_topic", e.stateReceived, func() any { return pyval.Ptr(e.AttrIsOn) })
	e.addSubscription(out, "percentage_state_topic", e.percentageReceived, func() any { return pyval.Ptr(e.AttrPercentage) })
	e.addSubscription(out, "preset_mode_state_topic", e.presetModeReceived, func() any { return pyval.Ptr(e.AttrPresetMode) })
	e.addSubscription(out, "oscillation_state_topic", e.oscillationReceived, func() any { return pyval.Ptr(e.AttrOscillating) })
	if _, ok := out["oscillation_state_topic"]; ok {
		e.AttrOscillating = new(false)
	}
	e.addSubscription(out, "direction_state_topic", e.directionReceived, func() any { return pyval.Ptr(e.AttrCurrentDirection) })
	return out
}

// subscribed is the rest of _subscribe_topics (nothing to restore).
func (e *mqttFan) subscribed() {}

// publish renders a command template and publishes it to the config's
// topic.
func (e *mqttFan) publish(ctx context.Context, topicKey string, cmd func() *commandTemplate, value any) error {
	var conf *pyval.Dict
	var c *commandTemplate
	e.Mutate(func() { conf, c = e.conf, cmd() })
	payload, err := c.render(value)
	if err != nil {
		return err
	}
	return e.publishWithConfig(ctx, getStr(conf, topicKey, ""), payload)
}

// optimisticWrite runs set under the attribute lock when the flag is on,
// then writes the state.
func (e *mqttFan) optimisticWrite(flag *bool, set func()) {
	var on bool
	e.Mutate(func() {
		if on = *flag; on {
			set()
		}
	})
	if on {
		entity.WriteState(e)
	}
}

// TurnOn is async_turn_on.
func (e *mqttFan) TurnOn(ctx context.Context, params *pyval.Dict) error {
	if err := e.publish(ctx, "command_topic", func() *commandTemplate { return e.cmdState },
		getStr(e.confLocked(), "payload_on", "ON")); err != nil {
		return err
	}
	if pct, _ := params.GetStr(fan.AttrPercentage); pyval.Truthy(pct) {
		if err := e.SetPercentage(ctx, pct.(int64)); err != nil {
			return err
		}
	}
	if mode, _ := params.GetStr(fan.AttrPresetMode); pyval.Truthy(mode) {
		if err := e.SetPresetMode(ctx, pyval.Str(mode)); err != nil {
			return err
		}
	}
	e.optimisticWrite(&e.optimistic, func() { e.AttrIsOn = new(true) })
	return nil
}

// TurnOff is async_turn_off.
func (e *mqttFan) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if err := e.publish(ctx, "command_topic", func() *commandTemplate { return e.cmdState },
		getStr(e.confLocked(), "payload_off", "OFF")); err != nil {
		return err
	}
	e.optimisticWrite(&e.optimistic, func() { e.AttrIsOn = new(false) })
	return nil
}

// SetPercentage is async_set_percentage.
func (e *mqttFan) SetPercentage(ctx context.Context, pct int64) error {
	var r [2]float64
	e.Mutate(func() { r = e.speedRange })
	value := int64(math.Ceil(color.ScaleToRangedValue([2]float64{1, 100}, r, float64(pct))))
	if err := e.publish(ctx, "percentage_command_topic", func() *commandTemplate { return e.cmdPercentage }, value); err != nil {
		return err
	}
	e.optimisticWrite(&e.optPercentage, func() { e.AttrPercentage = &pct })
	return nil
}

// SetPresetMode is async_set_preset_mode.
func (e *mqttFan) SetPresetMode(ctx context.Context, mode string) error {
	if err := e.publish(ctx, "preset_mode_command_topic", func() *commandTemplate { return e.cmdPresetMode }, mode); err != nil {
		return err
	}
	e.optimisticWrite(&e.optPresetMode, func() { e.AttrPresetMode = &mode })
	return nil
}

// Oscillate is async_oscillate.
func (e *mqttFan) Oscillate(ctx context.Context, on bool) error {
	key, def := "payload_oscillation_off", "oscillate_off"
	if on {
		key, def = "payload_oscillation_on", "oscillate_on"
	}
	if err := e.publish(ctx, "oscillation_command_topic", func() *commandTemplate { return e.cmdOscillation },
		getStr(e.confLocked(), key, def)); err != nil {
		return err
	}
	e.optimisticWrite(&e.optOscillation, func() { e.AttrOscillating = &on })
	return nil
}

// SetDirection is async_set_direction.
func (e *mqttFan) SetDirection(ctx context.Context, direction string) error {
	if err := e.publish(ctx, "direction_command_topic", func() *commandTemplate { return e.cmdDirection }, direction); err != nil {
		return err
	}
	e.optimisticWrite(&e.optDirection, func() { e.AttrCurrentDirection = &direction })
	return nil
}

// confLocked returns the config under the attribute lock.
func (e *mqttFan) confLocked() (conf *pyval.Dict) {
	e.Mutate(func() { conf = e.conf })
	return conf
}

// Available implements entity.Entity.
func (e *mqttFan) Available() bool { return e.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (e *mqttFan) PrepareToAddToHass(context.Context) error {
	e.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (e *mqttFan) AddedToHass(context.Context) error {
	e.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (e *mqttFan) WillRemoveFromHass(context.Context) { e.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (e *mqttFan) RemovedFromRegistry(ctx context.Context) { e.removedFromRegistry(ctx) }
