package mqtt

// This file is components/mqtt/trigger.py.

import (
	"fmt"
	"maps"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

const triggerLogger = "homeassistant.components.mqtt.trigger"

// TriggerPlatform is the mqtt trigger platform.
func (m *MQTT) TriggerPlatform() *trigger.Platform {
	return &trigger.Platform{Schema: triggerSchema, Attach: m.attachTrigger}
}

// validSubscribeTopicTemplate is valid_subscribe_topic_template.
func validSubscribeTopicTemplate(v *cv.V) schema.Validator {
	return func(x any) (any, error) {
		t, err := v.Template(x)
		if err != nil {
			return nil, err
		}
		if t.(*cv.Template).Static() {
			if _, err := validSubscribeTopic(x); err != nil {
				return nil, err
			}
		}
		return t, nil
	}
}

func triggerSchema(v *cv.V) schema.Validator {
	return trigger.Extend(v,
		f(schema.Required("platform"), schema.Literal(Domain)),
		f(schema.Required("topic"), validSubscribeTopicTemplate(v)),
		f(optional("payload"), v.Template),
		f(optional("value_template"), v.Template),
		f(def("encoding", defaultEncoding), validEncoding),
		f(def("qos", int64(0)), schema.All(schema.CoerceInt, schema.In(int64(0), int64(1), int64(2)))),
	)
}

func tmplOf(config *pyval.Dict, key string) *tmpl {
	v, ok := config.GetStr(key)
	if !ok {
		return nil
	}
	t := v.(*cv.Template)
	return &tmpl{src: t.Src, static: t.Static()}
}

// attachTrigger is async_attach_trigger.
func (m *MQTT) attachTrigger(_ *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	variables := info.VariablesMap()
	value := &valueTemplate{t: tmplOf(config, "value_template"), m: m}
	encoding := getStr(config, "encoding", defaultEncoding)
	qos := byte(getInt(config, "qos", 0))

	// MqttCommandTemplate(config.get(CONF_PAYLOAD)).async_render(None, variables)
	var wanted any
	if pt := tmplOf(config, "payload"); pt != nil {
		vars := map[string]any{"value": nil}
		maps.Copy(vars, variables)
		_, out, err := m.o.Template.RenderHA(pt.src, vars, template.RenderOptions{})
		if err != nil {
			te := template.AsError(err)
			return nil, &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "command_template_error",
				Placeholders: map[string]string{"error": te.Error(), "entity_id": "None", "command_template": pt.src},
				Order:        []string{"error", "entity_id", "command_template"},
				Message:      fmt.Sprintf("TemplateError: %s rendering template, template: '%s' and payload: None", te.Error(), pt.src)}
		}
		wanted = out
		if isBytesLiteral(out) {
			wanted = pyval.Bytes(outgoingPayload(out))
		}
	}

	topic, err := get(config, "topic").(*cv.Template).RenderString(variables)
	if err != nil {
		return nil, err
	}
	if _, err := validSubscribeTopic(topic); err != nil {
		return nil, err
	}

	listener := func(msg Message) {
		var payload any = msg.Payload
		if encoding != "" {
			p, ok := decode(msg.Payload, encoding)
			if !ok {
				// shortcut: HA names the job, not the trigger.
				m.log.Warn(fmt.Sprintf("Can't decode payload %s on %s with encoding %s (for mqtt trigger)",
					pyval.Repr(pyval.Bytes(msg.Payload)), msg.Topic, encoding))
				return
			}
			payload = p
		}
		if wanted != nil {
			got, err := value.render(payload, sentinelDefault)
			if err != nil {
				// shortcut: HA's callback raises and the client logs it.
				m.log.Error(err.Error(), "logger", triggerLogger)
				return
			}
			if got == sentinelDefault || !pyval.Truthy(pyPayload(got)) || !pyval.Equal(pyPayload(wanted), pyPayload(got)) {
				return
			}
		}
		kv := []any{"platform", "mqtt", "topic", msg.Topic, "payload", pyPayload(payload), "qos", int64(msg.QoS),
			"description", "mqtt topic " + msg.Topic}
		var raw []byte
		switch p := payload.(type) {
		case string:
			raw = []byte(p)
		case []byte:
			raw = p
		}
		if j, err := pyval.FromJSON(raw); err == nil {
			kv = append(kv, "payload_json", j)
		}
		action(info.Payload(kv...), nil)
	}
	m.hass.Log.Debug(fmt.Sprintf("Attaching MQTT trigger for topic: '%s', payload: '%s'", topic, pyval.Str(pyPayload(wanted))),
		"logger", triggerLogger)
	return m.Subscribe(topic, qos, listener)
}

func get(d *pyval.Dict, key string) any {
	v, _ := d.GetStr(key)
	return v
}
