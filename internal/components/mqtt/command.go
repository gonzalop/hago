package mqtt

// This file is the command side of HA's components/mqtt: MQTT_RW_SCHEMA
// (config.py), MqttCommandTemplate (models.py) and
// MqttEntity.async_publish_with_config with async_publish (entity.py,
// client.py).

import (
	"context"
	"fmt"
	"maps"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// baseFields is MQTT_BASE_SCHEMA.
func baseFields() []schema.Field {
	return []schema.Field{
		f(def("qos", int64(0)), validQoS),
		f(def("encoding", defaultEncoding), validEncoding),
		f(optional("group"), schema.All(schema.EnsureList, schema.ListOf(str))),
	}
}

// rwFields is MQTT_RW_SCHEMA.
func rwFields() []schema.Field {
	return append(baseFields(),
		f(schema.Required("command_topic"), validPublishTopic),
		f(def("optimistic", false), schema.Boolean),
		f(def("retain", false), schema.Boolean),
		f(optional("state_topic"), validSubscribeTopic),
	)
}

// commandTemplate is MqttCommandTemplate.
type commandTemplate struct {
	t *tmpl
	m *MQTT
	e *mqttEntity
}

// newCommandTemplate is MqttCommandTemplate(config.get(key)).
func (e *mqttEntity) newCommandTemplate(conf *pyval.Dict, key string) *commandTemplate {
	c := &commandTemplate{m: e.m, e: e}
	if v, ok := conf.GetStr(key); ok {
		c.t, _ = v.(*tmpl)
	}
	return c
}

// newValueTemplate is MqttValueTemplate(config.get(key),
// config_attributes=attrs).
func (e *mqttEntity) newValueTemplate(conf *pyval.Dict, key string, attrs map[string]any) *valueTemplate {
	v := &valueTemplate{m: e.m, e: e, attrs: attrs}
	if t, ok := conf.GetStr(key); ok {
		v.t, _ = t.(*tmpl)
	}
	return v
}

func optBool(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

// render is async_render: the value, or the template's output with a
// bytes literal made bytes (pyval.Bytes).
func (c *commandTemplate) render(value any) (any, error) { return c.renderVars(value, nil) }

// renderVars is async_render with variables.
func (c *commandTemplate) renderVars(value any, variables map[string]any) (any, error) {
	if c.t == nil {
		return value, nil
	}
	out := c.t.src
	if !c.t.static {
		vars := map[string]any{"value": value}
		entityID := c.e.pe.EntityBase().EntityID()
		vars["entity_id"] = entityID
		vars["name"] = c.e.nameValue()
		vars["this"] = c.m.o.Template.StateFromEntityID(entityID)
		maps.Copy(vars, variables)
		_, s, err := c.m.o.Template.RenderHA(c.t.src, vars, template.RenderOptions{})
		if err != nil {
			// async_render raises TemplateError wrapping the exception.
			te := template.AsError(err)
			return nil, &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "command_template_error",
				Placeholders: map[string]string{"error": te.Error(), "entity_id": entityID, "command_template": c.t.src},
				Order:        []string{"error", "entity_id", "command_template"},
				Message: fmt.Sprintf("TemplateError: %s rendering template for entity '%s', template: '%s' and payload: %s",
					te.Error(), entityID, c.t.src, pyval.Str(value))}
		}
		out = s
	}
	if isBytesLiteral(out) {
		return pyval.Bytes(outgoingPayload(out)), nil
	}
	return out, nil
}

// isBytesLiteral reports whether s converts to bytes
// (convert_outgoing_mqtt_payload).
func isBytesLiteral(s string) bool {
	if len(s) < 2 || s[0] != 'b' || (s[1] != '\'' && s[1] != '"') {
		return false
	}
	v, err := pyval.LiteralEval(s)
	if err != nil {
		return false
	}
	_, ok := v.(pyval.Bytes)
	return ok
}

// encode is str.encode(encoding) for the codecs hago knows.
func encode(s, encoding string) ([]byte, bool) {
	switch codec(encoding) {
	case "ascii":
		for _, r := range s {
			if r >= 0x80 {
				return nil, false
			}
		}
	case "latin-1":
		out := make([]byte, 0, len(s))
		for _, r := range s {
			if r > 0xff {
				return nil, false
			}
			out = append(out, byte(r))
		}
		return out, true
	}
	return []byte(s), true
}

// publishWithConfig is async_publish_with_config: payload is published
// with the entity's qos, retain, encoding and message_expiry_interval.
//
// shortcut: the message is not recorded for mqtt/device/debug_info
// (log_message); hago does not keep the transmitted messages.
func (e *mqttEntity) publishWithConfig(ctx context.Context, topic string, payload any) error {
	var conf *pyval.Dict
	e.pe.EntityBase().Mutate(func() { conf = e.conf })
	qos, enc := e.qosEncoding(conf)
	retain := boolOr(conf, "retain", false)
	var expiry *uint32
	if v, ok := conf.GetStr("message_expiry_interval"); ok {
		expiry = new(uint32(v.(int64)))
	}
	var b []byte
	switch p := payload.(type) {
	case nil:
	case pyval.Bytes:
		b = p
	default:
		if !e.m.enabled() {
			break // async_publish raises below
		}
		if enc == "" {
			e.m.log.Error(fmt.Sprintf("Can't pass-through payload for publishing %s on %s with no encoding set, need 'bytes' got <class '%s'>",
				pyval.Str(p), topic, pyval.TypeName(p)))
			return nil
		}
		var ok bool
		if b, ok = encode(pyval.Str(p), enc); !ok {
			e.m.log.Error(fmt.Sprintf("Can't encode payload for publishing %s on %s with encoding %s", pyval.Str(p), topic, enc))
			return nil
		}
	}
	return e.m.Publish(ctx, topic, b, qos, retain, expiry)
}
