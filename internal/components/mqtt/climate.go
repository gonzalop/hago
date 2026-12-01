package mqtt

// This file is HA's components/mqtt/climate.py.

import (
	"context"
	"fmt"
	"slices"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// climateBlocked is MQTT_CLIMATE_ATTRIBUTES_BLOCKED.
var climateBlocked = []string{climate.AttrFanModes, climate.AttrHVACModes, climate.AttrMaxHumidity,
	climate.AttrMaxTemp, climate.AttrMinHumidity, climate.AttrMinTemp, climate.AttrPresetModes,
	climate.AttrSwingHorizontalModes, climate.AttrSwingModes, climate.AttrTargetTempStep,
	climate.AttrCurrentHumidity, climate.AttrCurrentTemperature, climate.AttrFanMode, climate.AttrHVACAction,
	climate.AttrPresetMode, climate.AttrSwingHorizontalMode, climate.AttrSwingMode, climate.AttrHumidity,
	climate.AttrTemperature, climate.AttrTargetTempHigh, climate.AttrTargetTempLow}

// climateTopics are TOPIC_KEYS.
var climateTopics = []string{"action_topic", "current_humidity_topic", "current_temperature_topic",
	"fan_mode_command_topic", "fan_mode_state_topic", "target_humidity_command_topic",
	"target_humidity_state_topic", "mode_command_topic", "mode_state_topic", "power_command_topic",
	"preset_mode_command_topic", "preset_mode_state_topic", "swing_horizontal_mode_command_topic",
	"swing_horizontal_mode_state_topic", "swing_mode_command_topic", "swing_mode_state_topic",
	"temperature_command_topic", "temperature_high_command_topic", "temperature_high_state_topic",
	"temperature_low_command_topic", "temperature_low_state_topic", "temperature_state_topic"}

// climateValueTemplates are VALUE_TEMPLATE_KEYS.
var climateValueTemplates = []string{"current_humidity_template", "current_temperature_template",
	"fan_mode_state_template", "target_humidity_state_template", "mode_state_template", "action_template",
	"preset_mode_value_template", "swing_horizontal_mode_state_template", "swing_mode_state_template",
	"temperature_high_state_template", "temperature_low_state_template", "temperature_state_template"}

// climateCommandTemplates are COMMAND_TEMPLATE_KEYS.
var climateCommandTemplates = []string{"fan_mode_command_template", "target_humidity_command_template",
	"mode_command_template", "power_command_template", "preset_mode_command_template",
	"swing_horizontal_mode_command_template", "swing_mode_command_template", "temperature_command_template",
	"temperature_high_command_template", "temperature_low_command_template"}

// defaultClimateInitialTemperature is DEFAULT_CLIMATE_INITIAL_TEMPERATURE (°C).
const defaultClimateInitialTemperature = 21.0

// temperatureUnit is cv.temperature_unit.
func temperatureUnit(v any) (any, error) {
	switch s := pyval.Str(v); s {
	case "C", "c":
		return units.TemperatureCelsius, nil
	case "F", "f":
		return units.TemperatureFahrenheit, nil
	}
	return nil, schema.Errorf("invalid temperature unit (expected C or F)")
}

func strs(l []any) *pyval.List { return pyval.NewList(l...) }

// climate are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) climate() (yaml, discovery schema.Validator) {
	tpl := templateV(s.env)
	modes := func(items ...any) *pyval.List { return strs(items) }
	fields := append(append(baseFields(),
		f(optional("current_humidity_template"), tpl),
		f(optional("current_humidity_topic"), validSubscribeTopic),
		f(optional("current_temperature_template"), tpl),
		f(optional("current_temperature_topic"), validSubscribeTopic),
		f(optional("fan_mode_command_template"), tpl),
		f(optional("fan_mode_command_topic"), validPublishTopic),
		f(def("fan_modes", modes(climate.FanAuto, climate.FanLow, climate.FanMedium, climate.FanHigh)), schema.EnsureList),
		f(optional("fan_mode_state_template"), tpl),
		f(optional("fan_mode_state_topic"), validSubscribeTopic),
		f(optional("target_humidity_command_template"), tpl),
		f(optional("target_humidity_command_topic"), validPublishTopic),
		f(def("min_humidity", int64(climate.DefaultMinHumidity)), schema.PositiveFloat),
		f(def("max_humidity", int64(climate.DefaultMaxHumidity)), schema.PositiveFloat),
		f(optional("target_humidity_state_template"), tpl),
		f(optional("target_humidity_state_topic"), validSubscribeTopic),
		f(optional("mode_command_template"), tpl),
		f(optional("mode_command_topic"), validPublishTopic),
		f(def("modes", modes(climate.HVACAuto, climate.HVACOff, climate.HVACCool, climate.HVACHeat,
			climate.HVACDry, climate.HVACFanOnly)), schema.EnsureList),
		f(optional("mode_state_template"), tpl),
		f(optional("mode_state_topic"), validSubscribeTopic),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("optimistic", false), schema.Boolean),
		f(def("payload_on", "ON"), str),
		f(def("payload_off", "OFF"), str),
		f(optional("power_command_topic"), validPublishTopic),
		f(optional("power_command_template"), tpl),
		f(optional("precision"), schema.All(schema.CoerceFloat,
			schema.In(climate.PrecisionTenths, climate.PrecisionHalves, int64(climate.PrecisionWhole)))),
		f(def("retain", false), schema.Boolean),
		f(optional("action_template"), tpl),
		f(optional("action_topic"), validSubscribeTopic),
		f(schema.Inclusive("preset_mode_command_topic", "preset_modes"), validPublishTopic),
		f(schema.Inclusive("preset_modes", "preset_modes").WithDefault(pyval.NewList()), schema.EnsureList),
		f(optional("preset_mode_command_template"), tpl),
		f(optional("preset_mode_state_topic"), validSubscribeTopic),
		f(optional("preset_mode_value_template"), tpl),
		f(optional("swing_horizontal_mode_command_template"), tpl),
		f(optional("swing_horizontal_mode_command_topic"), validPublishTopic),
		f(def("swing_horizontal_modes", modes(climate.SwingOn, climate.SwingOff)), schema.EnsureList),
		f(optional("swing_horizontal_mode_state_template"), tpl),
		f(optional("swing_horizontal_mode_state_topic"), validSubscribeTopic),
		f(optional("swing_mode_command_template"), tpl),
		f(optional("swing_mode_command_topic"), validPublishTopic),
		f(def("swing_modes", modes(climate.SwingOn, climate.SwingOff)), schema.EnsureList),
		f(optional("swing_mode_state_template"), tpl),
		f(optional("swing_mode_state_topic"), validSubscribeTopic),
		f(optional("initial"), schema.CoerceFloat),
		f(optional("min_temp"), schema.CoerceFloat),
		f(optional("max_temp"), schema.CoerceFloat),
		f(def("temp_step", 1.0), schema.CoerceFloat),
		f(optional("temperature_command_template"), tpl),
		f(optional("temperature_command_topic"), validPublishTopic),
		f(optional("temperature_high_command_template"), tpl),
		f(optional("temperature_high_command_topic"), validPublishTopic),
		f(optional("temperature_high_state_topic"), validSubscribeTopic),
		f(optional("temperature_high_state_template"), tpl),
		f(optional("temperature_low_command_template"), tpl),
		f(optional("temperature_low_command_topic"), validPublishTopic),
		f(optional("temperature_low_state_template"), tpl),
		f(optional("temperature_low_state_topic"), validSubscribeTopic),
		f(optional("temperature_state_template"), tpl),
		f(optional("temperature_state_topic"), validSubscribeTopic),
		f(optional("temperature_unit"), temperatureUnit),
		f(optional("value_template"), tpl),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validClimatePresetModes, validHumidityRange, validHumidityState)
}

// validClimatePresetModes is valid_preset_mode_configuration.
func validClimatePresetModes(v any) (any, error) {
	conf := v.(*pyval.Dict)
	if in, _ := pyval.Contains(must(conf.GetStr("preset_modes")), climate.PresetNone); in {
		return nil, schema.Errorf("preset_modes must not include preset mode 'none'")
	}
	return conf, nil
}

func cfgFloat(conf *pyval.Dict, key string) float64 {
	switch v := must(conf.GetStr(key)).(type) {
	case int64:
		return float64(v)
	case float64:
		return v
	}
	return 0
}

// validHumidityRange is valid_humidity_range_configuration.
func validHumidityRange(v any) (any, error) {
	conf := v.(*pyval.Dict)
	lo, hi := cfgFloat(conf, "min_humidity"), cfgFloat(conf, "max_humidity")
	if lo >= hi {
		return nil, schema.Errorf("target_humidity_max must be > target_humidity_min")
	}
	if hi > 100 {
		return nil, schema.Errorf("max_humidity must be <= 100")
	}
	return conf, nil
}

// validHumidityState is valid_humidity_state_configuration.
func validHumidityState(v any) (any, error) {
	conf := v.(*pyval.Dict)
	if _, ok := conf.GetStr("target_humidity_state_topic"); ok {
		if _, ok := conf.GetStr("target_humidity_command_topic"); !ok {
			return nil, schema.Errorf("target_humidity_state_topic cannot be used without target_humidity_command_topic")
		}
	}
	return conf, nil
}

// mqttClimate is MqttClimate (with MqttTemperatureControlEntity).
type mqttClimate struct {
	climate.Entity
	mqttEntity

	topic                 map[string]string
	optimistic, optPreset bool
	featurePreset         bool
	singleAndRange        bool
	parkedTarget          *float64
	parkedRange           [2]*float64
	valueTpl              map[string]*valueTemplate
	cmdTpl                map[string]*commandTemplate
}

func newClimate(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	c := &mqttClimate{}
	c.init(c, m, climate.Domain, "MQTT HVAC", conf, entry, disc, climateBlocked)
	return c
}

func listStrs(v any) []string {
	items, _ := pyval.ToSlice(v)
	out := []string{}
	for _, it := range items {
		out = append(out, pyval.Str(it))
	}
	return out
}

func (c *mqttClimate) has(key string) bool { _, ok := c.topic[key]; return ok }

// setupFromConfig is MqttClimate._setup_from_config.
func (c *mqttClimate) setupFromConfig(conf *pyval.Dict) {
	c.AttrHVACModes = listStrs(must(conf.GetStr("modes")))
	modes := c.AttrHVACModes
	c.singleAndRange = slices.Contains(modes, climate.HVACHeatCool) &&
		(slices.Contains(modes, climate.HVACHeat) || slices.Contains(modes, climate.HVACCool))
	c.AttrNativeTemperatureUnit = getStr(conf, "temperature_unit", units.For(c.m.hass).Temperature)
	c.AttrMinTemp, c.AttrMaxTemp = entity.Opt[float64]{}, entity.Opt[float64]{}
	if hasKey(conf, "min_temp") {
		c.AttrMinTemp = entity.Set(cfgFloat(conf, "min_temp"))
	}
	if hasKey(conf, "max_temp") {
		c.AttrMaxTemp = entity.Set(cfgFloat(conf, "max_temp"))
	}
	// An int is the unvalidated default, which HA shows as an int.
	c.AttrMinHumidity, c.AttrMaxHumidity = entity.Opt[float64]{}, entity.Opt[float64]{}
	if v, ok := must(conf.GetStr("min_humidity")).(float64); ok {
		c.AttrMinHumidity = entity.Set(v)
	}
	if v, ok := must(conf.GetStr("max_humidity")).(float64); ok {
		c.AttrMaxHumidity = entity.Set(v)
	}
	c.AttrPrecision = entity.Opt[float64]{}
	if hasKey(conf, "precision") {
		c.AttrPrecision = entity.Set(cfgFloat(conf, "precision"))
	}
	c.AttrFanModes = listStrs(must(conf.GetStr("fan_modes")))
	c.AttrSwingHorizontalModes = listStrs(must(conf.GetStr("swing_horizontal_modes")))
	c.AttrSwingModes = listStrs(must(conf.GetStr("swing_modes")))
	step := cfgFloat(conf, "temp_step")
	c.AttrTargetTemperatureStep = &step

	c.topic = map[string]string{}
	for _, k := range climateTopics {
		if v, ok := conf.GetStr(k); ok && v != nil {
			c.topic[k] = pyval.Str(v)
		}
	}
	c.optimistic = conf.BoolOr("optimistic", false)
	opt := func(stateTopic string) bool { return c.optimistic || !c.has(stateTopic) }

	initTemp := defaultClimateInitialTemperature
	if hasKey(conf, "initial") {
		initTemp = cfgFloat(conf, "initial")
	} else if native := c.AttrNativeTemperatureUnit; native != units.TemperatureCelsius {
		if v, err := units.Temperature.Convert(initTemp, new(units.TemperatureCelsius), &native); err == nil {
			initTemp = v
		}
	}
	if opt("temperature_state_topic") {
		c.AttrNativeTargetTemperature = new(initTemp)
	}
	if opt("temperature_low_state_topic") {
		c.AttrNativeTargetTemperatureLow = new(initTemp)
	}
	if opt("temperature_high_state_topic") {
		c.AttrNativeTargetTemperatureHigh = new(initTemp)
	}
	if opt("fan_mode_state_topic") {
		c.AttrFanMode = new(climate.FanLow)
	}
	if opt("swing_horizontal_mode_state_topic") {
		c.AttrSwingHorizontalMode = new(climate.SwingOff)
	}
	if opt("swing_mode_state_topic") {
		c.AttrSwingMode = new(climate.SwingOff)
	}
	if opt("mode_state_topic") {
		c.AttrHVACMode = new(climate.HVACOff)
	}
	c.featurePreset = hasKey(conf, "preset_mode_command_topic")
	c.AttrPresetModes = []string{}
	if c.featurePreset {
		if presets := listStrs(must(conf.GetStr("preset_modes"))); len(presets) > 0 {
			c.AttrPresetModes = append([]string{climate.PresetNone}, presets...)
		}
		c.AttrPresetMode = new(climate.PresetNone)
	}
	c.optPreset = c.optimistic || !hasKey(conf, "preset_mode_state_topic")

	c.valueTpl = map[string]*valueTemplate{}
	for _, k := range climateValueTemplates {
		key := k
		if !hasKey(conf, k) {
			key = "value_template"
		}
		c.valueTpl[k] = c.newValueTemplate(conf, key, nil)
	}
	c.cmdTpl = map[string]*commandTemplate{}
	for _, k := range climateCommandTemplates {
		c.cmdTpl[k] = c.newCommandTemplate(conf, k)
	}

	sf := climate.FeatureTurnOn | climate.FeatureTurnOff
	either := func(a, b string) bool { return c.has(a) || c.has(b) }
	if either("temperature_state_topic", "temperature_command_topic") {
		sf |= climate.FeatureTargetTemperature
	}
	if either("temperature_low_state_topic", "temperature_low_command_topic") ||
		either("temperature_high_state_topic", "temperature_high_command_topic") {
		sf |= climate.FeatureTargetTemperatureRange
	}
	if c.has("target_humidity_command_topic") {
		sf |= climate.FeatureTargetHumidity
	}
	if either("fan_mode_state_topic", "fan_mode_command_topic") {
		sf |= climate.FeatureFanMode
	}
	if either("swing_horizontal_mode_state_topic", "swing_horizontal_mode_command_topic") {
		sf |= climate.FeatureSwingHorizontalMode
	}
	if either("swing_mode_state_topic", "swing_mode_command_topic") {
		sf |= climate.FeatureSwingMode
	}
	if c.featurePreset {
		sf |= climate.FeaturePresetMode
	}
	c.Attr.SupportedFeatures = &sf
}

// noUpdate is Undefined: the payload is ignored.
var noUpdate = new(float64)

// parseFloatPayload is _parse_float_payload: nil for None, noUpdate to
// ignore the payload.
func parseFloatPayload(m *MQTT, vt *valueTemplate, msg receiveMessage, tplName, name string) (*float64, error) {
	p, err := vt.render(msg.Payload, sentinelNone)
	if err != nil {
		return nil, err
	}
	if !pyval.Truthy(p) {
		m.log.Debug(fmt.Sprintf("Invalid empty payload for %s, ignoring update", name))
		return noUpdate, nil
	}
	if pyval.Equal(p, payloadNone) {
		return nil, nil
	}
	var v float64
	switch x := p.(type) {
	case string:
		if v, err = pyval.ParseFloat(x); err != nil {
			m.log.Error(fmt.Sprintf("Could not parse %s from %s", tplName, x))
			return noUpdate, nil
		}
	case float64:
		v = x
	case int64:
		v = float64(x)
	default:
		m.log.Error(fmt.Sprintf("Could not parse %s from %s", tplName, pyval.Str(p)))
		return noUpdate, nil
	}
	return &v, nil
}

func (c *mqttClimate) parseFloat(msg receiveMessage, tplName, name string) (*float64, error) {
	return parseFloatPayload(c.m, c.valueTpl[tplName], msg, tplName, name)
}

// floatReceived handles a numeric topic: set receives the value (nil for
// None) unless the payload is ignored.
func (c *mqttClimate) floatReceived(tplName, name string, set func(*float64)) func(receiveMessage) error {
	return func(msg receiveMessage) error {
		v, err := c.parseFloat(msg, tplName, name)
		if err != nil || v == noUpdate {
			return err
		}
		set(v)
		return nil
	}
}

// actionReceived is _handle_action_received.
var climateHVACActionsRepr = pyval.Repr(strs(anys(climate.HVACActions)))

func (c *mqttClimate) actionReceived(msg receiveMessage) error {
	p, err := c.valueTpl["action_template"].render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(p) {
		c.m.log.Debug(fmt.Sprintf("Invalid %s action: %s, ignoring", climateHVACActionsRepr, pyval.Str(p)))
		return nil
	}
	if pyval.Equal(p, payloadNone) {
		c.AttrHVACAction = nil
		return nil
	}
	a := pyval.Str(p)
	if !slices.Contains(climate.HVACActions, a) {
		c.m.log.Warn(fmt.Sprintf("Invalid %s action: %s", climateHVACActionsRepr, a))
		return nil
	}
	c.AttrHVACAction = &a
	return nil
}

// modeReceived is _handle_mode_received.
func (c *mqttClimate) modeReceived(tplName, listKey string, attr func() **string) func(receiveMessage) error {
	return func(msg receiveMessage) error {
		p, err := c.valueTpl[tplName].render(msg.Payload, sentinelNone)
		if err != nil {
			return err
		}
		if pyval.Equal(p, payloadNone) {
			*attr() = nil
			return nil
		}
		if in, _ := pyval.Contains(must(c.conf.GetStr(listKey)), p); !in {
			c.m.log.Warn(fmt.Sprintf("Invalid %s mode: %s", listKey, pyval.Str(p)))
			return nil
		}
		s := pyval.Str(p)
		*attr() = &s
		return nil
	}
}

// presetReceived is _handle_preset_mode_received.
func (c *mqttClimate) presetReceived(msg receiveMessage) error {
	p, err := c.valueTpl["preset_mode_value_template"].render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if pyval.Equal(p, climate.PresetNone) || pyval.Equal(p, payloadNone) {
		c.AttrPresetMode = new(climate.PresetNone)
		return nil
	}
	if !pyval.Truthy(p) {
		c.m.log.Debug(fmt.Sprintf("Ignoring empty preset_mode from '%s'", msg.Topic))
		return nil
	}
	mode := pyval.Str(p)
	if len(c.AttrPresetModes) == 0 || !slices.Contains(c.AttrPresetModes, mode) {
		c.m.log.Warn(fmt.Sprintf("'%s' received on topic %s. '%s' is not a valid preset mode",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, mode))
		return nil
	}
	c.AttrPresetMode = &mode
	return nil
}

// parkSingle is _park_single_setpoint.
func (c *mqttClimate) parkSingle() {
	if !c.singleAndRange || c.AttrNativeTargetTemperature == nil {
		return
	}
	c.parkedTarget = c.AttrNativeTargetTemperature
	c.AttrNativeTargetTemperature = nil
}

// parkRange is _park_range_setpoints.
func (c *mqttClimate) parkRange() {
	r := [2]*float64{c.AttrNativeTargetTemperatureLow, c.AttrNativeTargetTemperatureHigh}
	if !c.singleAndRange || (r[0] == nil && r[1] == nil) {
		return
	}
	c.parkedRange = r
	c.AttrNativeTargetTemperatureLow, c.AttrNativeTargetTemperatureHigh = nil, nil
}

// swapSetpoints is _swap_setpoints.
func (c *mqttClimate) swapSetpoints(mode string) {
	if !c.singleAndRange || !slices.Contains([]string{climate.HVACCool, climate.HVACHeat, climate.HVACHeatCool}, mode) {
		return
	}
	usesRange := mode == climate.HVACHeatCool
	if c.optimistic || !c.has("temperature_state_topic") {
		if usesRange {
			c.parkSingle()
		} else if c.AttrNativeTargetTemperature == nil {
			c.AttrNativeTargetTemperature = c.parkedTarget
		}
	}
	if c.optimistic || (!c.has("temperature_low_state_topic") && !c.has("temperature_high_state_topic")) {
		if !usesRange {
			c.parkRange()
		} else if c.AttrNativeTargetTemperatureLow == nil && c.AttrNativeTargetTemperatureHigh == nil {
			c.AttrNativeTargetTemperatureLow, c.AttrNativeTargetTemperatureHigh = c.parkedRange[0], c.parkedRange[1]
		}
	}
}

func modePtr(p **string) func() **string { return func() **string { return p } }

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (c *mqttClimate) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	add := func(key string, cb func(receiveMessage) error, track func() any) {
		c.addSubscription(out, key, cb, track)
	}
	add("action_topic", c.actionReceived, func() any { return pyval.Ptr(c.AttrHVACAction) })
	add("current_humidity_topic", c.floatReceived("current_humidity_template", "current humidity",
		func(v *float64) { c.AttrCurrentHumidity = pyval.Ptr(v) }), func() any { return c.AttrCurrentHumidity })
	add("target_humidity_state_topic", c.floatReceived("target_humidity_state_template", "target humidity",
		func(v *float64) { c.AttrTargetHumidity = pyval.Ptr(v) }), func() any { return c.AttrTargetHumidity })
	add("mode_state_topic", c.modeReceived("mode_state_template", "modes", modePtr(&c.AttrHVACMode)),
		func() any { return pyval.Ptr(c.AttrHVACMode) })
	add("fan_mode_state_topic", c.modeReceived("fan_mode_state_template", "fan_modes", modePtr(&c.AttrFanMode)),
		func() any { return pyval.Ptr(c.AttrFanMode) })
	add("swing_horizontal_mode_state_topic", c.modeReceived("swing_horizontal_mode_state_template",
		"swing_horizontal_modes", modePtr(&c.AttrSwingHorizontalMode)),
		func() any { return pyval.Ptr(c.AttrSwingHorizontalMode) })
	add("swing_mode_state_topic", c.modeReceived("swing_mode_state_template", "swing_modes", modePtr(&c.AttrSwingMode)),
		func() any { return pyval.Ptr(c.AttrSwingMode) })
	add("preset_mode_state_topic", c.presetReceived, func() any { return pyval.Ptr(c.AttrPresetMode) })
	add("current_temperature_topic", c.floatReceived("current_temperature_template", "current temperature",
		func(v *float64) { c.AttrNativeCurrentTemperature = v }), func() any { return pyval.Ptr(c.AttrNativeCurrentTemperature) })
	setpoints := func() any {
		return pyval.Tuple{pyval.Ptr(c.AttrNativeTargetTemperature), pyval.Ptr(c.AttrNativeTargetTemperatureLow),
			pyval.Ptr(c.AttrNativeTargetTemperatureHigh)}
	}
	add("temperature_state_topic", c.floatReceived("temperature_state_template", "target temperature",
		func(v *float64) {
			c.AttrNativeTargetTemperature = v
			if v != nil {
				c.parkRange()
			}
		}), setpoints)
	add("temperature_low_state_topic", c.floatReceived("temperature_low_state_template", "target temperature low",
		func(v *float64) {
			c.AttrNativeTargetTemperatureLow = v
			if v != nil {
				c.parkSingle()
			}
		}), setpoints)
	add("temperature_high_state_topic", c.floatReceived("temperature_high_state_template", "target temperature high",
		func(v *float64) {
			c.AttrNativeTargetTemperatureHigh = v
			if v != nil {
				c.parkSingle()
			}
		}), setpoints)
	return out
}

// publish is _publish: the command template's payload, when the topic is
// configured.
func (c *mqttClimate) publish(ctx context.Context, topicKey, tplKey string, value any) error {
	var topic string
	var ok bool
	var t *commandTemplate
	c.Mutate(func() { topic, ok = c.topic[topicKey]; t = c.cmdTpl[tplKey] })
	payload, err := t.render(value)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return c.publishWithConfig(ctx, topic, payload)
}

// optimisticWrite runs set under the attribute lock when the entity is
// optimistic or has no such state topic, then writes the state.
func (c *mqttClimate) optimisticWrite(stateTopic string, set func()) {
	var on bool
	c.Mutate(func() {
		if on = c.optimistic || !c.has(stateTopic); on {
			set()
		}
	})
	if on {
		entity.WriteState(c)
	}
}

func numArg(kw *pyval.Dict, key string) (float64, bool) {
	switch v := must(kw.GetStr(key)).(type) {
	case float64:
		return v, true
	case int64:
		return float64(v), true
	}
	return 0, false
}

// SetTemperature is async_set_temperature.
func (c *mqttClimate) SetTemperature(ctx context.Context, kw *pyval.Dict) error {
	if m, ok := kw.GetStr(climate.AttrHVACMode); ok && m != nil {
		mode := pyval.Str(m)
		if e, ok := m.(pyval.StrEnum); ok {
			mode = e.Value
		}
		if err := c.SetHVACMode(ctx, mode); err != nil {
			return err
		}
	}
	write := false
	set := func(arg, cmdTopic, tpl, stateTopic string, apply func(float64)) error {
		t, ok := numArg(kw, arg)
		if !ok {
			return nil
		}
		c.Mutate(func() {
			if c.optimistic || !c.has(stateTopic) {
				write = true
				apply(t)
			}
		})
		return c.publish(ctx, cmdTopic, tpl, t)
	}
	if err := set(climate.AttrTemperature, "temperature_command_topic", "temperature_command_template",
		"temperature_state_topic", func(t float64) {
			c.AttrNativeTargetTemperature = &t
			c.parkRange()
		}); err != nil {
		return err
	}
	if err := set(climate.AttrTargetTempLow, "temperature_low_command_topic", "temperature_low_command_template",
		"temperature_low_state_topic", func(t float64) {
			c.AttrNativeTargetTemperatureLow = &t
			c.parkSingle()
		}); err != nil {
		return err
	}
	if err := set(climate.AttrTargetTempHigh, "temperature_high_command_topic", "temperature_high_command_template",
		"temperature_high_state_topic", func(t float64) {
			c.AttrNativeTargetTemperatureHigh = &t
			c.parkSingle()
		}); err != nil {
		return err
	}
	if write {
		entity.WriteState(c)
	}
	return nil
}

// SetHumidity is async_set_humidity.
func (c *mqttClimate) SetHumidity(ctx context.Context, h int64) error {
	if err := c.publish(ctx, "target_humidity_command_topic", "target_humidity_command_template", h); err != nil {
		return err
	}
	c.optimisticWrite("target_humidity_state_topic", func() { c.AttrTargetHumidity = h })
	return nil
}

// SetSwingHorizontalMode is async_set_swing_horizontal_mode.
func (c *mqttClimate) SetSwingHorizontalMode(ctx context.Context, mode string) error {
	if err := c.publish(ctx, "swing_horizontal_mode_command_topic", "swing_horizontal_mode_command_template", mode); err != nil {
		return err
	}
	c.optimisticWrite("swing_horizontal_mode_state_topic", func() { c.AttrSwingHorizontalMode = &mode })
	return nil
}

// SetSwingMode is async_set_swing_mode.
func (c *mqttClimate) SetSwingMode(ctx context.Context, mode string) error {
	if err := c.publish(ctx, "swing_mode_command_topic", "swing_mode_command_template", mode); err != nil {
		return err
	}
	c.optimisticWrite("swing_mode_state_topic", func() { c.AttrSwingMode = &mode })
	return nil
}

// SetFanMode is async_set_fan_mode.
func (c *mqttClimate) SetFanMode(ctx context.Context, mode string) error {
	if err := c.publish(ctx, "fan_mode_command_topic", "fan_mode_command_template", mode); err != nil {
		return err
	}
	c.optimisticWrite("fan_mode_state_topic", func() { c.AttrFanMode = &mode })
	return nil
}

// SetHVACMode is async_set_hvac_mode.
func (c *mqttClimate) SetHVACMode(ctx context.Context, mode string) error {
	if err := c.publish(ctx, "mode_command_topic", "mode_command_template", mode); err != nil {
		return err
	}
	c.optimisticWrite("mode_state_topic", func() {
		c.AttrHVACMode = &mode
		c.swapSetpoints(mode)
	})
	return nil
}

// SetPresetMode is async_set_preset_mode.
func (c *mqttClimate) SetPresetMode(ctx context.Context, mode string) error {
	if err := c.publish(ctx, "preset_mode_command_topic", "preset_mode_command_template", mode); err != nil {
		return err
	}
	var on bool
	c.Mutate(func() {
		if on = c.optPreset; on {
			c.AttrPresetMode = &mode
		}
	})
	if on {
		entity.WriteState(c)
	}
	return nil
}

// power publishes payload_on or payload_off to the power command topic,
// reporting whether the topic is configured.
func (c *mqttClimate) power(ctx context.Context, payloadKey, def string) (bool, error) {
	var conf *pyval.Dict
	c.Mutate(func() { conf = c.conf })
	if !hasKey(conf, "power_command_topic") {
		return false, nil
	}
	return true, c.publish(ctx, "power_command_topic", "power_command_template", getStr(conf, payloadKey, def))
}

// TurnOn is async_turn_on.
func (c *mqttClimate) TurnOn(ctx context.Context) error {
	if ok, err := c.power(ctx, "payload_on", "ON"); ok || err != nil {
		return err
	}
	return climate.DefaultTurnOn(ctx, c)
}

// TurnOff is async_turn_off.
func (c *mqttClimate) TurnOff(ctx context.Context) error {
	if ok, err := c.power(ctx, "payload_off", "OFF"); ok || err != nil {
		if err == nil {
			var on bool
			c.Mutate(func() {
				if on = c.optimistic; on {
					c.AttrHVACMode = new(climate.HVACOff)
				}
			})
			if on {
				entity.WriteState(c)
			}
		}
		return err
	}
	return climate.DefaultTurnOff(ctx, c)
}

// Available implements entity.Entity.
func (c *mqttClimate) Available() bool { return c.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (c *mqttClimate) PrepareToAddToHass(context.Context) error {
	c.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (c *mqttClimate) AddedToHass(context.Context) error {
	c.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (c *mqttClimate) WillRemoveFromHass(context.Context) { c.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (c *mqttClimate) RemovedFromRegistry(ctx context.Context) { c.removedFromRegistry(ctx) }
