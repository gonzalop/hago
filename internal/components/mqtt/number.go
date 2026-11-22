package mqtt

// This file is HA's components/mqtt/number.py.

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"unicode"

	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// number are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) number() (yaml, discovery schema.Validator) {
	fields := append(append(rwFields(), entityCommonFields(s.env, s.log)...),
		f(optional("command_template"), templateV(s.env)),
		f(optional("device_class"), schema.Any(number.DeviceClassesSchema, schema.Literal(nil))),
		f(def("max", number.DefaultMaxValue), schema.CoerceFloat),
		f(def("min", number.DefaultMinValue), schema.CoerceFloat),
		f(def("mode", number.ModeAuto), schema.CoerceEnum("NumberMode", number.ModeAuto, number.ModeBox, number.ModeSlider)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_reset", payloadNone), str),
		f(def("step", number.DefaultStep), schema.All(schema.CoerceFloat, schema.Range(schema.RangeOpts{Min: 1e-3}))),
		f(optional("unit_of_measurement"), schema.Any(str, schema.Literal(nil))),
		f(optional("value_template"), templateV(s.env)),
	)
	return platformSchemas(fields, validateNumber)
}

// validateNumber is validate_config.
func validateNumber(v any) (any, error) {
	conf := v.(*pyval.Dict)
	if u, ok := conf.GetStr("unit_of_measurement"); ok {
		if a, ok := sensor.AmbiguousUnits[pyval.Str(u)]; ok && u != nil {
			_ = conf.Set("unit_of_measurement", a)
		}
	}
	if must(conf.GetStr("min")).(float64) > must(conf.GetStr("max")).(float64) {
		return nil, schema.Errorf("max must be >= min")
	}
	return conf, nil
}

// mqttNumber is MqttNumber.
type mqttNumber struct {
	number.RestoreEntity
	mqttEntity

	cmd *commandTemplate
	tpl *valueTemplate
	// isInt is whether the native value is a Python int.
	isInt bool
}

func newNumber(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	n := &mqttNumber{}
	n.init(n, m, number.Domain, "MQTT Number", conf, entry, disc, []string{number.AttrMax, number.AttrMin, number.AttrStep})
	return n
}

// setupFromConfig is MqttNumber._setup_from_config.
func (n *mqttNumber) setupFromConfig(conf *pyval.Dict) {
	n.Attr.AssumedState = boolOr(conf, "optimistic", false)
	n.cmd = n.newCommandTemplate(conf, "command_template")
	n.tpl = n.newValueTemplate(conf, "value_template", nil)
	n.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
	n.AttrMode = entity.Set(pyval.Str(must(conf.GetStr("mode"))))
	n.AttrNativeMaxValue = entity.Set(must(conf.GetStr("max")).(float64))
	n.AttrNativeMinValue = entity.Set(must(conf.GetStr("min")).(float64))
	n.AttrNativeStep = entity.Set(new(must(conf.GetStr("step")).(float64)))
	n.AttrNativeUnitOfMeasurement = entity.Set(optStr(conf, "unit_of_measurement"))
}

// pyNum is the native value as Python has it.
func pyNum(v float64, isInt bool) any {
	if isInt {
		return int64(v)
	}
	return v
}

// messageReceived is _message_received.
//
// shortcut: a numeric payload with non-ASCII digits is not a Number; HA's
// int() takes any decimal digits.
func (n *mqttNumber) messageReceived(msg receiveMessage) error {
	p, err := n.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyval.Str(pyPayload(p))
	if trimSpace(payload) == "" {
		n.m.log.Debug(fmt.Sprintf("Ignoring empty state update from '%s'", msg.Topic))
		return nil
	}
	var val *float64
	isInt := false
	switch {
	case payload == getStr(n.conf, "payload_reset", payloadNone):
	case isNumeric(payload):
		i, err := strconv.ParseInt(payload, 10, 64)
		if err != nil {
			n.m.log.Warn(fmt.Sprintf("Payload '%s' is not a Number", pyval.Str(pyPayload(msg.Payload))))
			return nil
		}
		val, isInt = new(float64(i)), true
	default:
		x, err := pyval.ParseFloat(payload)
		if err != nil {
			n.m.log.Warn(fmt.Sprintf("Payload '%s' is not a Number", pyval.Str(pyPayload(msg.Payload))))
			return nil
		}
		val = &x
	}
	if val != nil {
		lo, hi := n.NativeMinValue(), n.NativeMaxValue()
		if *val < lo || *val > hi {
			n.m.log.Error(fmt.Sprintf("Invalid value for %s: %s (range %s - %s)",
				n.EntityID(), pyval.Str(pyNum(*val, isInt)), pyval.Str(lo), pyval.Str(hi)))
			return nil
		}
	}
	n.AttrNativeValue, n.isInt = val, isInt
	return nil
}

// isNumeric is str.isnumeric.
func isNumeric(s string) bool {
	for _, r := range s {
		if !unicode.IsNumber(r) {
			return false
		}
	}
	return s != ""
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (n *mqttNumber) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	n.addSubscription(out, "state_topic", n.messageReceived, func() any {
		if n.AttrNativeValue == nil {
			return nil
		}
		return pyNum(*n.AttrNativeValue, n.isInt)
	})
	if len(out) == 0 {
		n.Attr.AssumedState = true
	}
	return out
}

// subscribed is the rest of _subscribe_topics.
func (n *mqttNumber) subscribed() {
	n.Mutate(func() {
		if !n.Attr.AssumedState {
			return
		}
		x := n.LastExtraData()
		if x == nil {
			return
		}
		d := number.ExtraStoredDataFromDict(x.AsDict())
		if d == nil {
			return
		}
		raw, _ := x.AsDict().GetStr("native_value")
		_, isInt := raw.(int64)
		n.AttrNativeValue, n.isInt = d.NativeValue, isInt
	})
}

// State is NumberEntity.state with the native value's int kept.
func (n *mqttNumber) State() any {
	st := n.RestoreEntity.State()
	if v, ok := st.(float64); ok && n.isInt && n.AttrNativeValue != nil && v == *n.AttrNativeValue {
		return int64(v)
	}
	return st
}

// ExtraRestoreStateData saves the native value as an int when it is one.
func (n *mqttNumber) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	x, err := n.RestoreEntity.ExtraRestoreStateData()
	if err != nil || !n.isInt || n.AttrNativeValue == nil {
		return x, err
	}
	d := x.AsDict()
	_ = d.Set("native_value", int64(*n.AttrNativeValue))
	return &entity.RestoredExtraData{JSON: d}, nil
}

// SetNativeValue is async_set_native_value.
func (n *mqttNumber) SetNativeValue(ctx context.Context, value float64) error {
	isInt := value == math.Trunc(value) && !math.IsInf(value, 0)
	var conf *pyval.Dict
	var cmd *commandTemplate
	n.Mutate(func() { conf, cmd = n.conf, n.cmd })
	payload, err := cmd.render(pyNum(value, isInt))
	if err != nil {
		return err
	}
	var assumed bool
	n.Mutate(func() {
		if assumed = n.Attr.AssumedState; assumed {
			n.AttrNativeValue, n.isInt = &value, isInt
		}
	})
	if assumed {
		entity.WriteState(n)
	}
	return n.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// Available implements entity.Entity.
func (n *mqttNumber) Available() bool { return n.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (n *mqttNumber) PrepareToAddToHass(context.Context) error {
	n.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (n *mqttNumber) AddedToHass(ctx context.Context) error {
	if err := n.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}
	n.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (n *mqttNumber) WillRemoveFromHass(context.Context) { n.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (n *mqttNumber) RemovedFromRegistry(ctx context.Context) { n.removedFromRegistry(ctx) }
