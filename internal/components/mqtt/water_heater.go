package mqtt

// This file is HA's components/mqtt/water_heater.py.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/waterheater"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// waterHeaterBlocked is MQTT_WATER_HEATER_ATTRIBUTES_BLOCKED.
var waterHeaterBlocked = []string{
	waterheater.AttrCurrentTemperature,
	waterheater.AttrMaxTemp,
	waterheater.AttrMinTemp,
	waterheater.AttrTargetTemperature,
	waterheater.AttrOperationList,
	waterheater.AttrOperationMode,
}

// waterHeaterTopics are TOPIC_KEYS.
var waterHeaterTopics = []string{
	"current_temperature_topic",
	"mode_command_topic",
	"mode_state_topic",
	"power_command_topic",
	"temperature_command_topic",
	"temperature_state_topic",
}

// waterHeaterValueTemplates are VALUE_TEMPLATE_KEYS.
var waterHeaterValueTemplates = []string{
	"current_temperature_template",
	"mode_state_template",
	"temperature_state_template",
}

// waterHeaterCommandTemplates are COMMAND_TEMPLATE_KEYS.
var waterHeaterCommandTemplates = []string{
	"mode_command_template",
	"temperature_command_template",
	"power_command_template",
}

// waterHeaterPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) waterHeaterPlatform() (yaml, discovery schema.Validator) {
	tpl := templateV(s.env)
	defaultModes := strs([]any{
		waterheater.StateEco,
		waterheater.StateElectric,
		waterheater.StateGas,
		waterheater.StateHeatPump,
		waterheater.StateHighDemand,
		waterheater.StatePerformance,
		entity.StateOff,
	})
	fields := append(append(baseFields(),
		f(optional("current_temperature_template"), tpl),
		f(optional("current_temperature_topic"), validSubscribeTopic),
		f(optional("mode_command_template"), tpl),
		f(optional("mode_command_topic"), validPublishTopic),
		f(def("modes", defaultModes), schema.EnsureList),
		f(optional("mode_state_template"), tpl),
		f(optional("mode_state_topic"), validSubscribeTopic),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("optimistic", false), schema.Boolean),
		f(def("payload_on", "ON"), str),
		f(def("payload_off", "OFF"), str),
		f(optional("power_command_topic"), validPublishTopic),
		f(optional("power_command_template"), tpl),
		f(optional("precision"), schema.All(schema.CoerceFloat,
			schema.In(waterheater.PrecisionTenths, waterheater.PrecisionHalves, int64(waterheater.PrecisionWhole)))),
		f(def("retain", false), schema.Boolean),
		f(optional("initial"), schema.CoerceFloat),
		f(optional("min_temp"), schema.CoerceFloat),
		f(optional("max_temp"), schema.CoerceFloat),
		f(optional("temperature_command_template"), tpl),
		f(optional("temperature_command_topic"), validPublishTopic),
		f(optional("temperature_state_template"), tpl),
		f(optional("temperature_state_topic"), validSubscribeTopic),
		f(optional("temperature_unit"), temperatureUnit),
		f(optional("value_template"), tpl),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttWaterHeater is MqttWaterHeater.
type mqttWaterHeater struct {
	waterheater.Entity
	mqttEntity

	topic      map[string]string
	optimistic bool
	valueTpl   map[string]*valueTemplate
	cmdTpl     map[string]*commandTemplate
}

func newWaterHeater(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	w := &mqttWaterHeater{}
	w.init(w, m, waterheater.Domain, "MQTT Water Heater", conf, entry, disc, waterHeaterBlocked)
	return w
}

func (w *mqttWaterHeater) has(key string) bool { _, ok := w.topic[key]; return ok }

// setupFromConfig is MqttWaterHeater._setup_from_config.
func (w *mqttWaterHeater) setupFromConfig(conf *pyval.Dict) {
	w.AttrOperationList = listStrs(must(conf.GetStr("modes")))
	w.AttrNativeTemperatureUnit = getStr(conf, "temperature_unit", units.For(w.m.hass).Temperature)
	w.AttrMinTemp, w.AttrMaxTemp = entity.Opt[float64]{}, entity.Opt[float64]{}
	if hasKey(conf, "min_temp") {
		w.AttrMinTemp = entity.Set(cfgFloat(conf, "min_temp"))
	}
	if hasKey(conf, "max_temp") {
		w.AttrMaxTemp = entity.Set(cfgFloat(conf, "max_temp"))
	}
	w.AttrPrecision = entity.Opt[float64]{}
	if hasKey(conf, "precision") {
		w.AttrPrecision = entity.Set(cfgFloat(conf, "precision"))
	}

	w.topic = map[string]string{}
	for _, k := range waterHeaterTopics {
		if v, ok := conf.GetStr(k); ok && v != nil {
			w.topic[k] = pyval.Str(v)
		}
	}
	w.optimistic = boolOr(conf, "optimistic", false)

	initTemp := float64(waterheater.DefaultMinTemp)
	if hasKey(conf, "initial") {
		initTemp = cfgFloat(conf, "initial")
	} else if native := w.AttrNativeTemperatureUnit; native != units.TemperatureFahrenheit {
		if v, err := units.Temperature.Convert(initTemp, new(units.TemperatureFahrenheit), &native); err == nil {
			initTemp = v
		}
	}
	if w.optimistic || !w.has("temperature_state_topic") {
		w.AttrNativeTargetTemperature = &initTemp
	}
	if w.optimistic || !w.has("mode_state_topic") {
		w.AttrCurrentOperation = new(entity.StateOff)
	}

	w.valueTpl = map[string]*valueTemplate{}
	for _, k := range waterHeaterValueTemplates {
		key := k
		if !hasKey(conf, k) {
			key = "value_template"
		}
		w.valueTpl[k] = w.newValueTemplate(conf, key, nil)
	}
	w.cmdTpl = map[string]*commandTemplate{}
	for _, k := range waterHeaterCommandTemplates {
		w.cmdTpl[k] = w.newCommandTemplate(conf, k)
	}

	var sf int64
	if w.has("temperature_state_topic") || w.has("temperature_command_topic") {
		sf |= waterheater.FeatureTargetTemperature
	}
	if w.has("mode_state_topic") || w.has("mode_command_topic") {
		sf |= waterheater.FeatureOperationMode
	}
	if w.has("power_command_topic") {
		sf |= waterheater.FeatureOnOff
	}
	w.Attr.SupportedFeatures = &sf
}

// currentModeReceived is _handle_current_mode_received.
func (w *mqttWaterHeater) currentModeReceived(msg receiveMessage) error {
	p, err := w.valueTpl["mode_state_template"].render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyval.Str(pyPayload(p))
	if strings.TrimSpace(payload) == "" {
		w.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' for current operation after rendering for topic %s",
			payload, msg.Topic))
		return nil
	}
	if payload == payloadNone {
		w.AttrCurrentOperation = nil
		return nil
	}
	if !slices.Contains(w.AttrOperationList, payload) {
		w.m.log.Warn(fmt.Sprintf("Invalid modes mode: %s", payload))
		return nil
	}
	w.AttrCurrentOperation = &payload
	return nil
}

func (w *mqttWaterHeater) floatReceived(tplName, name string, set func(*float64)) func(receiveMessage) error {
	return func(msg receiveMessage) error {
		v, err := parseFloatPayload(w.m, w.valueTpl[tplName], msg, tplName, name)
		if err != nil || v == noUpdate {
			return err
		}
		set(v)
		return nil
	}
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (w *mqttWaterHeater) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	w.addSubscription(out, "mode_state_topic", w.currentModeReceived, func() any { return pyval.Ptr(w.AttrCurrentOperation) })
	w.addSubscription(out, "current_temperature_topic",
		w.floatReceived("current_temperature_template", "current temperature", func(v *float64) { w.AttrNativeCurrentTemperature = v }),
		func() any { return pyval.Ptr(w.AttrNativeCurrentTemperature) })
	w.addSubscription(out, "temperature_state_topic",
		w.floatReceived("temperature_state_template", "target temperature", func(v *float64) { w.AttrNativeTargetTemperature = v }),
		func() any { return pyval.Ptr(w.AttrNativeTargetTemperature) })
	return out
}

func (w *mqttWaterHeater) publish(ctx context.Context, topicKey, tplKey string, value any) error {
	var topic string
	var ok bool
	var t *commandTemplate
	w.Mutate(func() { topic, ok = w.topic[topicKey]; t = w.cmdTpl[tplKey] })
	payload, err := t.render(value)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return w.publishWithConfig(ctx, topic, payload)
}

func (w *mqttWaterHeater) optimisticWrite(stateTopic string, set func()) {
	var on bool
	w.Mutate(func() {
		if on = w.optimistic || !w.has(stateTopic); on {
			set()
		}
	})
	if on {
		entity.WriteState(w)
	}
}

// SetTemperature is async_set_temperature.
func (w *mqttWaterHeater) SetTemperature(ctx context.Context, kw *pyval.Dict) error {
	if m, ok := kw.GetStr(waterheater.AttrOperationMode); ok && m != nil {
		if err := w.SetOperationMode(ctx, pyval.Str(m)); err != nil {
			return err
		}
	}
	temp, _ := numArg(kw, waterheater.AttrTargetTemperature)
	if err := w.publish(ctx, "temperature_command_topic", "temperature_command_template", temp); err != nil {
		return err
	}
	w.optimisticWrite("temperature_state_topic", func() { w.AttrNativeTargetTemperature = &temp })
	return nil
}

// SetOperationMode is async_set_operation_mode.
func (w *mqttWaterHeater) SetOperationMode(ctx context.Context, mode string) error {
	if err := w.publish(ctx, "mode_command_topic", "mode_command_template", mode); err != nil {
		return err
	}
	w.optimisticWrite("mode_state_topic", func() { w.AttrCurrentOperation = &mode })
	return nil
}

func (w *mqttWaterHeater) power(ctx context.Context, payloadKey, def string) error {
	var conf *pyval.Dict
	w.Mutate(func() { conf = w.conf })
	if !hasKey(conf, "power_command_topic") {
		return nil
	}
	return w.publish(ctx, "power_command_topic", "power_command_template", getStr(conf, payloadKey, def))
}

// TurnOn is async_turn_on.
func (w *mqttWaterHeater) TurnOn(ctx context.Context) error {
	return w.power(ctx, "payload_on", "ON")
}

// TurnOff is async_turn_off.
func (w *mqttWaterHeater) TurnOff(ctx context.Context) error {
	return w.power(ctx, "payload_off", "OFF")
}

// Available implements entity.Entity.
func (w *mqttWaterHeater) Available() bool { return w.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (w *mqttWaterHeater) PrepareToAddToHass(context.Context) error {
	w.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (w *mqttWaterHeater) AddedToHass(context.Context) error {
	w.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (w *mqttWaterHeater) WillRemoveFromHass(context.Context) { w.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (w *mqttWaterHeater) RemovedFromRegistry(ctx context.Context) { w.removedFromRegistry(ctx) }
