package mqtt

// This file is HA's components/mqtt/siren.py.

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// sirenPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) sirenPlatform() (yaml, discovery schema.Validator) {
	fields := append(append(rwFields(),
		f(optional("available_tones"), schema.EnsureList),
		f(optional("command_template"), templateV(s.env)),
		f(optional("command_off_template"), templateV(s.env)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_off", "OFF"), str),
		f(def("payload_on", "ON"), str),
		f(optional("state_off"), str),
		f(optional("state_on"), str),
		f(optional("state_value_template"), templateV(s.env)),
		f(def("support_duration", true), schema.Boolean),
		f(def("support_volume_set", true), schema.Boolean),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// sirenBlocked is MQTT_SIREN_ATTRIBUTES_BLOCKED.
var sirenBlocked = []string{siren.AttrDuration, siren.AttrTone, siren.AttrVolumeLevel, siren.AttrAvailableTones}

// sirenSupported is SUPPORTED_ATTRIBUTES.
var sirenSupported = []struct {
	attr    string
	feature int64
}{
	{siren.AttrDuration, siren.FeatureDuration},
	{siren.AttrTone, siren.FeatureTones},
	{siren.AttrVolumeLevel, siren.FeatureVolumeSet},
}

var sirenTurnOnSchema = schema.NewDict(schema.PreventExtra, siren.TurnOnFields...).Validate

// mqttSiren is MqttSiren.
type mqttSiren struct {
	siren.Entity
	mqttEntity

	stateOn, stateOff string
	optimistic        bool
	extra             *pyval.Dict // _extra_attributes
	cmd, cmdOff       *commandTemplate
	tpl               *valueTemplate
}

func newSiren(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	s := &mqttSiren{}
	s.init(s, m, siren.Domain, "MQTT Siren", conf, entry, disc, sirenBlocked)
	return s
}

// setupFromConfig is MqttSiren._setup_from_config.
func (s *mqttSiren) setupFromConfig(conf *pyval.Dict) {
	s.stateOn, s.stateOff = getStr(conf, "state_on", ""), getStr(conf, "state_off", "")
	if s.stateOn == "" {
		s.stateOn = getStr(conf, "payload_on", "ON")
	}
	if s.stateOff == "" {
		s.stateOff = getStr(conf, "payload_off", "OFF")
	}
	s.extra = pyval.NewDict()
	features := siren.FeatureTurnOff | siren.FeatureTurnOn
	if boolOr(conf, "support_duration", true) {
		features |= siren.FeatureDuration
		_ = s.extra.Set(siren.AttrDuration, nil)
	}
	s.AttrAvailableTones = entity.Opt[any]{}
	if tones, _ := conf.GetStr("available_tones"); pyval.Truthy(tones) {
		features |= siren.FeatureTones
		s.AttrAvailableTones = entity.Set(tones)
		_ = s.extra.Set(siren.AttrTone, nil)
	}
	if boolOr(conf, "support_volume_set", true) {
		features |= siren.FeatureVolumeSet
		_ = s.extra.Set(siren.AttrVolumeLevel, nil)
	}
	s.Attr.SupportedFeatures = &features
	_, hasState := conf.GetStr("state_topic")
	s.optimistic = boolOr(conf, "optimistic", false) || !hasState
	s.Attr.AssumedState = s.optimistic
	if s.optimistic {
		s.AttrIsOn = new(false)
	} else {
		s.AttrIsOn = nil
	}
	s.cmd = s.newCommandTemplate(conf, "command_template")
	s.cmdOff = s.newCommandTemplate(conf, "command_off_template")
	if s.cmdOff.t == nil {
		s.cmdOff = s.cmd
	}
	s.tpl = s.newValueTemplate(conf, "state_value_template", nil)
}

// stateReceived is _state_message_received.
func (s *mqttSiren) stateReceived(msg receiveMessage) error {
	p, err := s.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyPayload(p)
	if str, _ := payload.(string); !pyval.Truthy(payload) || str == "{}" {
		s.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' after rendering for topic %s", pyval.Str(payload), msg.Topic))
		return nil
	}
	var data *pyval.Dict
	if str, ok := payload.(string); ok && (str == s.stateOn || str == s.stateOff || str == payloadNone) {
		data = pyval.DictOf("state", str)
	} else {
		var raw []byte
		switch x := payload.(type) {
		case string:
			raw = []byte(x)
		case pyval.Bytes:
			raw = x
		}
		j, err := pyval.FromJSON(raw)
		if err != nil {
			s.m.log.Warn(fmt.Sprintf("No valid (JSON) payload detected after processing payload '{}' on topic %s", msg.Topic))
			return nil
		}
		d, ok := j.(*pyval.Dict)
		if !ok {
			s.callbackError(msg)
			return nil
		}
		data = d
		s.m.log.Debug(fmt.Sprintf("JSON payload detected after processing payload '%s' on topic %s", pyval.Repr(data), msg.Topic))
	}
	if st, ok := data.GetStr("state"); ok {
		if pyval.Equal(st, s.stateOn) {
			s.AttrIsOn = new(true)
		}
		if pyval.Equal(st, s.stateOff) {
			s.AttrIsOn = new(false)
		}
		if pyval.Equal(st, payloadNone) {
			s.AttrIsOn = nil
		}
		data.Delete("state")
	}
	if data.Len() == 0 {
		return nil
	}
	v, err := sirenTurnOnSchema(data)
	if err != nil {
		s.m.log.Warn(fmt.Sprintf("Unable to update siren state attributes from payload '%s': %s", pyval.Repr(data), err.Error()))
		return nil
	}
	s.extra = s.extra.Copy()
	params, err := siren.ProcessTurnOnParams(s, v.(*pyval.Dict))
	if err != nil {
		// process_turn_on_params' ServiceValidationError escapes the
		// callback.
		s.callbackError(msg)
		return nil
	}
	s.update(params)
	return nil
}

// callbackError logs an exception escaping _state_message_received.
//
// shortcut: the message without the traceback.
func (s *mqttSiren) callbackError(msg receiveMessage) {
	s.m.log.Error(fmt.Sprintf("Exception in _state_message_received when handling msg on '%s': '%s'",
		msg.Topic, pyval.Str(pyPayload(msg.Payload))))
}

// update is _update: the supported attributes in data that changed.
func (s *mqttSiren) update(data *pyval.Dict) {
	f := int64(0)
	if sf := s.Attr.SupportedFeatures; sf != nil {
		f = *sf
	}
	for _, a := range sirenSupported {
		if f&a.feature == 0 {
			continue
		}
		v, ok := data.GetStr(a.attr)
		if !ok {
			continue
		}
		if old, _ := s.extra.GetStr(a.attr); !pyval.Equal(v, old) {
			_ = s.extra.Set(a.attr, v)
		}
	}
}

// ExtraStateAttributes is extra_state_attributes: the siren attributes
// and the JSON attributes.
//
// shortcut: the siren attributes come first; HA merges both through a set
// of items, in hash order.
func (s *mqttSiren) ExtraStateAttributes() *pyval.Dict {
	json, _ := s.Attr.ExtraStateAttributes.Get()
	if json != nil && json.Len() > 0 {
		out := s.extra.Copy()
		for i := range json.Len() {
			k, v := json.At(i)
			_ = out.Set(k, v)
		}
		return out
	}
	if s.extra.Len() == 0 {
		return nil
	}
	return s.extra
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (s *mqttSiren) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	s.addSubscription(out, "state_topic", s.stateReceived, func() any { return []any{pyval.Ptr(s.AttrIsOn), s.extra} })
	if len(out) == 0 {
		s.optimistic = true
	}
	return out
}

// publish is _async_publish.
func (s *mqttSiren) publish(ctx context.Context, conf *pyval.Dict, cmd *commandTemplate, value string, variables *pyval.Dict) error {
	vars := pyval.DictOf("state", value)
	if variables != nil {
		for i := range variables.Len() {
			k, v := variables.At(i)
			_ = vars.Set(k, v)
		}
	}
	var payload any
	if cmd.t != nil {
		m := map[string]any{}
		for i := range vars.Len() {
			k, v := vars.At(i)
			m[pyval.Str(k)] = v
		}
		p, err := cmd.renderVars(value, m)
		if err != nil {
			return err
		}
		payload = p
	} else {
		b, err := pyval.Orjson(vars)
		if err != nil {
			return err
		}
		payload = string(b)
	}
	if !pyval.Truthy(payload) || pyval.Str(payload) == payloadNone {
		return nil
	}
	return s.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// TurnOn is async_turn_on.
func (s *mqttSiren) TurnOn(ctx context.Context, params *pyval.Dict) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	s.Mutate(func() { conf, cmd = s.conf, s.cmd })
	if err := s.publish(ctx, conf, cmd, getStr(conf, "payload_on", "ON"), params); err != nil {
		return err
	}
	var optimistic bool
	s.Mutate(func() {
		if optimistic = s.optimistic; optimistic {
			s.m.log.Debug(fmt.Sprintf("Writing state attributes %s", pyval.Repr(params)))
			s.AttrIsOn = new(true)
			s.update(params)
		}
	})
	if optimistic {
		entity.WriteState(s)
	}
	return nil
}

// TurnOff is async_turn_off.
func (s *mqttSiren) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	s.Mutate(func() { conf, cmd = s.conf, s.cmdOff })
	if err := s.publish(ctx, conf, cmd, getStr(conf, "payload_off", "OFF"), nil); err != nil {
		return err
	}
	var optimistic bool
	s.Mutate(func() {
		if optimistic = s.optimistic; optimistic {
			s.AttrIsOn = new(false)
		}
	})
	if optimistic {
		entity.WriteState(s)
	}
	return nil
}

// Available implements entity.Entity.
func (s *mqttSiren) Available() bool { return s.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (s *mqttSiren) PrepareToAddToHass(context.Context) error {
	s.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (s *mqttSiren) AddedToHass(context.Context) error {
	s.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (s *mqttSiren) WillRemoveFromHass(context.Context) { s.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (s *mqttSiren) RemovedFromRegistry(ctx context.Context) { s.removedFromRegistry(ctx) }
