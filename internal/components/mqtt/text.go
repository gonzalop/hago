package mqtt

// This file is HA's components/mqtt/text.py.

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/text"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// text are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) text() (yaml, discovery schema.Validator) {
	fields := append(append(rwFields(),
		f(optional("command_template"), templateV(s.env)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("max", int64(text.MaxLengthState)), schema.PositiveInt),
		f(def("min", int64(0)), schema.PositiveInt),
		f(def("mode", text.ModeText), schema.In(text.ModeText, text.ModePassword)),
		f(optional("pattern"), isRegex),
		f(optional("value_template"), templateV(s.env)),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validTextSize)
}

// isRegex is cv.is_regex; the pattern is kept as its source.
func isRegex(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf(fmt.Sprintf("value %s is of the wrong type for a regular expression", pyval.Str(v)))
	}
	if _, err := pyre.Compile(s, 0); err != nil {
		return nil, schema.Errorf(fmt.Sprintf("value %s is not a valid regular expression", s))
	}
	return s, nil
}

// validTextSize is valid_text_size_configuration.
func validTextSize(v any) (any, error) {
	conf := v.(*pyval.Dict)
	lo, hi := must(conf.GetStr("min")).(int64), must(conf.GetStr("max")).(int64)
	if lo > hi {
		return nil, schema.Errorf("text length min must be <= max")
	}
	if hi > text.MaxLengthState {
		return nil, schema.Errorf(fmt.Sprintf("max text length must be <= %d", text.MaxLengthState))
	}
	return conf, nil
}

// mqttText is MqttTextEntity.
type mqttText struct {
	text.Entity
	mqttEntity

	optimistic bool
	cmd        *commandTemplate
	tpl        *valueTemplate
}

func newText(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	t := &mqttText{}
	t.AttrNativeValue = entity.Set[*string](nil)
	t.init(t, m, text.Domain, "MQTT Text", conf, entry, disc,
		[]string{text.AttrMax, text.AttrMin, text.AttrMode, text.AttrPattern})
	return t
}

// setupFromConfig is MqttTextEntity._setup_from_config.
func (t *mqttText) setupFromConfig(conf *pyval.Dict) {
	t.AttrNativeMax = entity.Set(must(conf.GetStr("max")).(int64))
	t.AttrNativeMin = entity.Set(must(conf.GetStr("min")).(int64))
	t.AttrMode = entity.Set(pyval.Str(must(conf.GetStr("mode"))))
	t.AttrPattern = entity.Set(optStr(conf, "pattern"))
	t.cmd = t.newCommandTemplate(conf, "command_template")
	t.tpl = t.newValueTemplate(conf, "value_template", nil)
	_, hasState := conf.GetStr("state_topic")
	t.optimistic = boolOr(conf, "optimistic", false) || !hasState
	t.Attr.AssumedState = t.optimistic
}

// stateReceived is _handle_state_message_received.
func (t *mqttText) stateReceived(msg receiveMessage) error {
	p, err := t.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyval.Str(pyPayload(p))
	if t.stateTooLong(payload, msg) {
		return nil
	}
	t.AttrNativeValue = entity.Set(&payload)
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (t *mqttText) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	t.addSubscription(out, "state_topic", t.stateReceived, func() any {
		v, _ := t.AttrNativeValue.Get()
		return nilStrAny(v)
	})
	return out
}

// SetValue is async_set_value.
func (t *mqttText) SetValue(ctx context.Context, value string) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	t.Mutate(func() { conf, cmd = t.conf, t.cmd })
	payload, err := cmd.render(value)
	if err != nil {
		return err
	}
	if err := t.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload); err != nil {
		return err
	}
	var optimistic bool
	t.Mutate(func() {
		if optimistic = t.optimistic; optimistic {
			t.AttrNativeValue = entity.Set(&value)
		}
	})
	if optimistic {
		entity.WriteState(t)
	}
	return nil
}

// Available implements entity.Entity.
func (t *mqttText) Available() bool { return t.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (t *mqttText) PrepareToAddToHass(context.Context) error {
	t.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (t *mqttText) AddedToHass(ctx context.Context) error {
	if err := t.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	t.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (t *mqttText) WillRemoveFromHass(context.Context) { t.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (t *mqttText) RemovedFromRegistry(ctx context.Context) { t.removedFromRegistry(ctx) }
