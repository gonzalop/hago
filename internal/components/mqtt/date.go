package mqtt

// This file is HA's components/mqtt/date.py, with the dateutil parsing
// shared by date.py, time.py and datetime.py.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/date"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// dateTimeFields are the schema fields of the date, time and datetime
// platforms, before extra ones.
func (s *schemas) dateTimeFields(extra ...schema.Field) []schema.Field {
	return append(append(append(rwFields(),
		f(optional("command_template"), templateV(s.env)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(optional("value_template"), templateV(s.env)),
	), extra...), entityCommonFields(s.env, s.log)...)
}

// datePlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) datePlatform() (yaml, discovery schema.Validator) {
	return platformSchemas(s.dateTimeFields())
}

var bareTimeRe = regexp.MustCompile(`^(\d{1,2}):(\d{2})(?::(\d{2})(?:\.(\d{1,6}))?)?$`)

// parseDateutil is dateutil.parser.parse: false is its ParserError. A
// bare time is on today's date (system local time).
//
// shortcut: only ISO 8601 dates, date-times and bare HH:MM[:SS[.f]]
// times; dateutil's other formats ("Jan 2 2026", "2026/01/02", "10 PM")
// are rejected.
func (e *mqttEntity) parseDateutil(s string) (pyval.DateTime, bool) {
	s = strings.TrimSpace(s)
	if dt, ok, err := dtutil.ParseDatetimeErr(s); ok && err == nil {
		return dt, true
	}
	m := bareTimeRe.FindStringSubmatch(s)
	if m == nil {
		return pyval.DateTime{}, false
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	us := 0
	if m[4] != "" {
		us, _ = strconv.Atoi((m[4] + "00000")[:6])
	}
	if n(1) > 23 || n(2) > 59 || n(3) > 59 {
		return pyval.DateTime{}, false
	}
	y, mo, d := e.m.hass.Now().Local().Date()
	return pyval.NewDateTime(time.Date(y, mo, d, n(1), n(2), n(3), us*1000, time.UTC), nil), true
}

// dateTimeReceived is the common start of _handle_state_message_received:
// the rendered payload, and whether to parse it (false for "None", which
// clears the value, and for an empty payload, which is ignored).
func (e *mqttEntity) dateTimeReceived(tpl *valueTemplate, msg receiveMessage, clearValue func()) (string, bool, error) {
	p, err := tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return "", false, err
	}
	payload := pyval.Str(pyPayload(p))
	switch payload {
	case payloadNone:
		clearValue()
		return "", false, nil
	case "":
		e.m.log.Debug(fmt.Sprintf("Ignoring empty state payload on topic %s for entity %s", msg.Topic, e.pe.EntityBase().EntityID()))
		return "", false, nil
	}
	return payload, true, nil
}

// invalidExpression logs a payload dateutil cannot parse.
func (e *mqttEntity) invalidExpression(what string, msg receiveMessage) {
	e.m.log.Warn(fmt.Sprintf("Invalid received %s expression on topic %s for entity %s, got %s",
		what, msg.Topic, e.pe.EntityBase().EntityID(), pyval.Str(pyPayload(msg.Payload))))
}

// publishValue is async_set_value's publish: the ISO value through the
// command template, with value as a variable.
func (e *mqttEntity) publishValue(ctx context.Context, cmd *commandTemplate, iso string, value any) error {
	var conf *pyval.Dict
	e.pe.EntityBase().Mutate(func() { conf = e.conf })
	payload, err := cmd.renderVars(iso, map[string]any{"value": value})
	if err != nil {
		return err
	}
	return e.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// mqttDate is MqttDateEntity.
type mqttDate struct {
	date.Entity
	mqttEntity

	optimistic bool
	cmd        *commandTemplate
	tpl        *valueTemplate
}

func newDate(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	d := &mqttDate{}
	d.AttrNativeValue = entity.Set[*pyval.Date](nil)
	d.init(d, m, date.Domain, "MQTT Date", conf, entry, disc, nil)
	return d
}

// setupFromConfig is MqttDateEntity._setup_from_config.
func (d *mqttDate) setupFromConfig(conf *pyval.Dict) {
	d.cmd = d.newCommandTemplate(conf, "command_template")
	d.tpl = d.newValueTemplate(conf, "value_template", nil)
	_, hasState := conf.GetStr("state_topic")
	d.optimistic = boolOr(conf, "optimistic", false) || !hasState
	d.Attr.AssumedState = d.optimistic
}

// stateReceived is _handle_state_message_received.
func (d *mqttDate) stateReceived(msg receiveMessage) error {
	payload, ok, err := d.dateTimeReceived(d.tpl, msg, func() { d.AttrNativeValue = entity.Set[*pyval.Date](nil) })
	if !ok {
		return err
	}
	dt, ok := d.parseDateutil(payload)
	if !ok {
		d.invalidExpression("date", msg)
		return nil
	}
	w := dt.Wall()
	d.AttrNativeValue = entity.Set(&pyval.Date{Year: w.Year(), Month: w.Month(), Day: w.Day()})
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (d *mqttDate) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	d.addSubscription(out, "state_topic", d.stateReceived, func() any {
		if v, _ := d.AttrNativeValue.Get(); v != nil {
			return *v
		}
		return nil
	})
	return out
}

// SetValue is async_set_value.
func (d *mqttDate) SetValue(ctx context.Context, value pyval.Date) error {
	var cmd *commandTemplate
	d.Mutate(func() { cmd = d.cmd })
	if err := d.publishValue(ctx, cmd, value.PyStr(), value); err != nil {
		return err
	}
	var optimistic bool
	d.Mutate(func() {
		if optimistic = d.optimistic; optimistic {
			d.AttrNativeValue = entity.Set(&value)
		}
	})
	if optimistic {
		entity.WriteState(d)
	}
	return nil
}

// Available implements entity.Entity.
func (d *mqttDate) Available() bool { return d.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (d *mqttDate) PrepareToAddToHass(context.Context) error {
	d.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (d *mqttDate) AddedToHass(ctx context.Context) error {
	if err := d.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	d.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (d *mqttDate) WillRemoveFromHass(context.Context) { d.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (d *mqttDate) RemovedFromRegistry(ctx context.Context) { d.removedFromRegistry(ctx) }
