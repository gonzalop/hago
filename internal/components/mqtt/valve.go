package mqtt

// This file is HA's components/mqtt/valve.py.

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// resetOpeningClosing is RESET_CLOSING_OPENING.
const resetOpeningClosing = "reset_opening_closing"

// valve are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) valve() (yaml, discovery schema.Validator) {
	strOrNone := schema.Any(str, schema.Literal(nil))
	fields := append(append(baseFields(),
		f(optional("command_topic"), validPublishTopic),
		f(optional("command_template"), templateV(s.env)),
		f(optional("device_class"), schema.Any(valve.DeviceClassesSchema, schema.Literal(nil))),
		f(optional("name"), strOrNone),
		f(def("optimistic", false), schema.Boolean),
		f(optional("payload_close"), strOrNone),
		f(optional("payload_open"), strOrNone),
		f(optional("payload_stop"), strOrNone),
		f(def("position_closed", int64(0)), schema.CoerceInt),
		f(def("position_open", int64(100)), schema.CoerceInt),
		f(def("reports_position", false), schema.Boolean),
		f(def("retain", false), schema.Boolean),
		f(optional("state_closed"), str),
		f(def("state_closing", valve.StateClosing), str),
		f(optional("state_open"), str),
		f(def("state_opening", valve.StateOpening), str),
		f(optional("state_topic"), validSubscribeTopic),
		f(optional("value_template"), templateV(s.env)),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validateValve)
}

// validateValve is _validate_and_add_defaults.
func validateValve(v any) (any, error) {
	conf := v.(*pyval.Dict)
	noPosition := []string{"payload_close", "payload_open", "state_closed", "state_open"}
	if pyval.Truthy(must(conf.GetStr("reports_position"))) {
		for _, k := range noPosition {
			if _, ok := conf.GetStr(k); ok {
				return nil, schema.Errorf("Options `payload_open`, `payload_close`, `state_open` and " +
					"`state_closed` are not allowed if the valve reports a position.")
			}
		}
	}
	out := pyval.DictOf("payload_close", "CLOSE", "payload_open", "OPEN",
		"state_open", valve.StateOpen, "state_closed", valve.StateClosed)
	for i := range conf.Len() {
		k, x := conf.At(i)
		_ = out.Set(k, x)
	}
	return out, nil
}

// mqttValve is MqttValve.
type mqttValve struct {
	valve.Entity
	mqttEntity

	optimistic bool
	posRange   [2]float64
	cmd        *commandTemplate
	tpl        *valueTemplate
}

func newValve(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	v := &mqttValve{}
	v.init(v, m, valve.Domain, "MQTT Valve", conf, entry, disc, []string{valve.AttrCurrentPosition})
	return v
}

// setupFromConfig is MqttValve._setup_from_config.
//
// shortcut: position_closed + 1 equal to position_open makes an empty
// range; HA fails with a ZeroDivisionError on a position, hago gets
// meaningless percentages.
func (v *mqttValve) setupFromConfig(conf *pyval.Dict) {
	reports := pyval.Truthy(must(conf.GetStr("reports_position")))
	v.AttrReportsPosition = &reports
	closed, open := cfgInt(conf, "position_closed"), cfgInt(conf, "position_open")
	v.posRange = [2]float64{float64(closed + 1), float64(open)}
	v.optimistic = boolOr(conf, "optimistic", false) || !hasKey(conf, "state_topic")
	v.Attr.AssumedState = v.optimistic
	v.cmd = v.newCommandTemplate(conf, "command_template")
	v.tpl = v.newValueTemplate(conf, "value_template", map[string]any{"position_open": open, "position_closed": closed})
	v.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
	sf := int64(0)
	if _, ok := conf.GetStr("command_topic"); ok {
		if hasKey(conf, "payload_open") {
			sf |= valve.FeatureOpen
		}
		if hasKey(conf, "payload_close") {
			sf |= valve.FeatureClose
		}
	}
	if reports {
		sf |= valve.FeatureSetPosition
	}
	if hasKey(conf, "payload_stop") {
		sf |= valve.FeatureStop
	}
	v.Attr.SupportedFeatures = &sf
}

// updateState is _update_state; nil is None.
func (v *mqttValve) updateState(state *string) {
	v.AttrIsOpening = new(state != nil && *state == valve.StateOpening)
	v.AttrIsClosing = new(state != nil && *state == valve.StateClosing)
	if *v.AttrReportsPosition {
		return
	}
	if state == nil {
		v.AttrIsClosed = nil
	} else {
		v.AttrIsClosed = new(*state == valve.StateClosed)
	}
}

func cfgEq(conf *pyval.Dict, key string, x any) bool {
	c, ok := conf.GetStr(key)
	return ok && pyval.Equal(c, x)
}

// binaryUpdate is _process_binary_valve_update.
func (v *mqttValve) binaryUpdate(msg receiveMessage, payload any) {
	var state *string
	switch {
	case cfgEq(v.conf, "state_opening", payload):
		state = new(valve.StateOpening)
	case cfgEq(v.conf, "state_closing", payload):
		state = new(valve.StateClosing)
	case cfgEq(v.conf, "state_open", payload):
		state = new(valve.StateOpen)
	case cfgEq(v.conf, "state_closed", payload):
		state = new(valve.StateClosed)
	case pyval.Equal(payload, payloadNone):
	default:
		v.m.log.Warn(fmt.Sprintf("Payload received on topic '%s' is not one of [open, closed, opening, closing], got: %s",
			msg.Topic, pyval.Str(payload)))
		return
	}
	v.updateState(state)
}

// positionUpdate is _process_position_valve_update.
func (v *mqttValve) positionUpdate(msg receiveMessage, posPayload, statePayload any) error {
	var state *string
	switch {
	case cfgEq(v.conf, "state_opening", statePayload):
		state = new(valve.StateOpening)
	case cfgEq(v.conf, "state_closing", statePayload):
		state = new(valve.StateClosing)
	case pyval.Equal(statePayload, payloadNone):
		v.AttrCurrentValvePosition = nil
		return nil
	}
	positionSet := false
	if state == nil || !pyval.Equal(posPayload, statePayload) {
		x, err := pyval.PyFloat(posPayload)
		if pe, ok := err.(*pyval.Error); ok && pe.Kind == "ValueError" {
			v.m.log.Debug(fmt.Sprintf("Ignoring non numeric payload '%s' received on topic '%s'", pyval.Str(posPayload), msg.Topic))
		} else if err != nil {
			return err
		} else {
			pos := min(100, max(0, toPercentage(v.posRange, x)))
			v.AttrCurrentValvePosition = &pos
			if state == nil {
				state = new(resetOpeningClosing)
			}
			positionSet = true
		}
	}
	if pyval.Truthy(statePayload) && state == nil && !positionSet {
		v.m.log.Warn(fmt.Sprintf("Payload received on topic '%s' is not one of [opening, closing], got: %s",
			msg.Topic, pyval.Str(statePayload)))
		return nil
	}
	v.updateState(state)
	return nil
}

// stateReceived is _state_message_received.
func (v *mqttValve) stateReceived(msg receiveMessage) error {
	p, err := v.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyPayload(p)
	if !pyval.Truthy(payload) {
		v.m.log.Debug(fmt.Sprintf("Ignoring empty state message from '%s'", msg.Topic))
		return nil
	}
	posPayload, statePayload := payload, payload
	var raw []byte
	switch x := payload.(type) {
	case string:
		raw = []byte(x)
	case pyval.Bytes:
		raw = x
	}
	reports := *v.AttrReportsPosition
	if j, err := pyval.FromJSON(raw); err == nil {
		if d, ok := j.(*pyval.Dict); ok {
			_, hasPos := d.GetStr("position")
			_, hasState := d.GetStr("state")
			if reports && !hasPos {
				v.m.log.Warn(fmt.Sprintf("Missing required `position` attribute in json payload on topic '%s', got: %s",
					msg.Topic, pyval.Str(payload)))
				return nil
			}
			if !reports && !hasState {
				v.m.log.Warn(fmt.Sprintf("Missing required `state` attribute in json payload  on topic '%s', got: %s",
					msg.Topic, pyval.Str(payload)))
				return nil
			}
			posPayload, _ = d.GetStr("position")
			statePayload, _ = d.GetStr("state")
		}
	}
	if reports {
		return v.positionUpdate(msg, posPayload, statePayload)
	}
	v.binaryUpdate(msg, statePayload)
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (v *mqttValve) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	v.addSubscription(out, "state_topic", v.stateReceived, func() any {
		var pos any
		if v.AttrCurrentValvePosition != nil {
			pos = *v.AttrCurrentValvePosition
		}
		return []any{pos, pyval.Ptr(v.AttrIsClosed), pyval.Ptr(v.AttrIsClosing), pyval.Ptr(v.AttrIsOpening)}
	})
	return out
}

// publish renders value with the command template and publishes it to
// the command topic, then applies fn under the attribute lock when
// optimistic.
func (v *mqttValve) publish(ctx context.Context, value any, vars map[string]any, fn func()) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	v.Mutate(func() { conf, cmd = v.conf, v.cmd })
	payload, err := cmd.renderVars(value, vars)
	if err != nil {
		return err
	}
	topic, ok := conf.GetStr("command_topic")
	if !ok {
		return pyval.Errorf("KeyError", "'command_topic'")
	}
	if err := v.publishWithConfig(ctx, pyval.Str(topic), payload); err != nil {
		return err
	}
	if fn == nil {
		return nil
	}
	var opt bool
	v.Mutate(func() {
		if opt = v.optimistic; opt {
			fn()
		}
	})
	if opt {
		entity.WriteState(v)
	}
	return nil
}

// OpenValve is async_open_valve.
func (v *mqttValve) OpenValve(ctx context.Context) error {
	var p any
	v.Mutate(func() { p = must(v.conf.GetStr("payload_open")) })
	return v.publish(ctx, p, nil, func() { v.updateState(new(valve.StateOpen)) })
}

// CloseValve is async_close_valve.
func (v *mqttValve) CloseValve(ctx context.Context) error {
	var p any
	v.Mutate(func() { p = must(v.conf.GetStr("payload_close")) })
	return v.publish(ctx, p, nil, func() { v.updateState(new(valve.StateClosed)) })
}

// StopValve is async_stop_valve.
func (v *mqttValve) StopValve(ctx context.Context) error {
	var p any
	var ok bool
	v.Mutate(func() { p, ok = v.conf.GetStr("payload_stop") })
	if !ok {
		return pyval.Errorf("KeyError", "'payload_stop'")
	}
	return v.publish(ctx, p, nil, nil)
}

// SetValvePosition is async_set_valve_position.
func (v *mqttValve) SetValvePosition(ctx context.Context, pos int64) error {
	var r [2]float64
	var closed, open int64
	v.Mutate(func() {
		r, closed, open = v.posRange, cfgInt(v.conf, "position_closed"), cfgInt(v.conf, "position_open")
	})
	vars := map[string]any{"position": pos, "position_open": open, "position_closed": closed}
	return v.publish(ctx, fromPercentage(r, pos), vars, func() {
		state := valve.StateOpen
		if pos == closed {
			state = valve.StateClosed
		}
		v.updateState(&state)
		v.AttrCurrentValvePosition = &pos
	})
}

// Available implements entity.Entity.
func (v *mqttValve) Available() bool { return v.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (v *mqttValve) PrepareToAddToHass(context.Context) error {
	v.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (v *mqttValve) AddedToHass(context.Context) error {
	v.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (v *mqttValve) WillRemoveFromHass(context.Context) { v.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (v *mqttValve) RemovedFromRegistry(ctx context.Context) { v.removedFromRegistry(ctx) }
