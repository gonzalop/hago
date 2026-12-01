package mqtt

// This file is HA's components/mqtt/light/schema_json.py.

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// lightJSONFields is PLATFORM_SCHEMA_MODERN_JSON without the common
// entity fields.
func (s *schemas) lightJSONFields() []schema.Field {
	return append(append(rwFields(), lightCommonFields()...),
		f(def("brightness", false), schema.Boolean),
		scaleField("brightness_scale"),
		f(def("effect", false), schema.Boolean),
		f(def("flash", true), schema.Boolean),
		f(def("flash_time_long", int64(10)), schema.PositiveInt),
		f(def("flash_time_short", int64(2)), schema.PositiveInt),
		f(optional("supported_color_modes"), schema.All(schema.EnsureList,
			schema.ListOf(schema.In(anys(light.ValidColorModes)...)), uniqueModes)),
		f(def("transition", true), schema.Boolean),
		scaleField("white_scale"),
	)
}

func anys(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

// mqttLightJSON is MqttLightJson.
type mqttLightJSON struct {
	lightBase

	optimistic bool
}

// setupFromConfig is MqttLightJson._setup_from_config. The supported
// features are or-ed into the previous ones, as HA does.
func (l *mqttLightJSON) setupFromConfig(conf *pyval.Dict) {
	l.conf = conf
	l.setupCommon(conf)
	l.optimistic = conf.BoolOr("optimistic", false) || !hasKey(conf, "state_topic")
	l.Attr.AssumedState = l.optimistic
	var sf int64
	if p := l.Attr.SupportedFeatures; p != nil {
		sf = *p
	}
	for k, bit := range map[string]int64{"effect": light.FeatureEffect, "flash": light.FeatureFlash, "transition": light.FeatureTransition} {
		if conf.BoolOr(k, false) {
			sf |= bit
		}
	}
	l.Attr.SupportedFeatures = &sf
	switch modes, _ := conf.GetStr("supported_color_modes"); {
	case modes != nil && len(modes.(*pyval.List).Items) > 0:
		l.AttrSupportedColorModes = nil
		for _, m := range modes.(*pyval.List).Items {
			l.AttrSupportedColorModes = append(l.AttrSupportedColorModes, pyval.Str(m))
		}
		l.AttrColorMode = new(light.ColorModeUnknown)
		if len(l.AttrSupportedColorModes) == 1 {
			l.AttrColorMode = new(l.AttrSupportedColorModes[0])
		}
	case conf.BoolOr("brightness", false):
		l.AttrSupportedColorModes = []string{light.ColorModeBrightness}
		l.AttrColorMode = new(light.ColorModeBrightness)
	default:
		l.AttrSupportedColorModes = []string{light.ColorModeOnOff}
		l.AttrColorMode = new(light.ColorModeOnOff)
	}
}

// item is v[key] for a JSON value.
func item(v any, key string) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, pyval.TypeError("'%s' object is not subscriptable", pyval.TypeName(v))
	}
	x, ok := d.GetStr(key)
	if !ok {
		return nil, pyval.Errorf("KeyError", "%s", pyval.Repr(key))
	}
	return x, nil
}

// colorValues are float() or int() of values["color"][key] for keys.
func colorValues[T any](values *pyval.Dict, conv func(any) (T, error), keys ...string) ([]T, error) {
	c, err := item(values, "color")
	if err != nil {
		return nil, err
	}
	out := make([]T, len(keys))
	for i, k := range keys {
		v, err := item(c, k)
		if err != nil {
			return nil, err
		}
		if out[i], err = conv(v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// updateColor is _update_color.
//
// shortcut: a Kelvin color_temp that is not an integer is logged as an
// invalid color value; HA stores it as it is.
func (l *mqttLightJSON) updateColor(values *pyval.Dict) error {
	raw, _ := values.GetStr("color_mode")
	mode, isStr := raw.(string)
	if !isStr || !l.supports(mode) {
		l.m.log.Warn(fmt.Sprintf("Invalid color mode '%s' received for entity %s", pyval.Str(raw), l.EntityID()))
		return nil
	}
	err := func() error {
		switch mode {
		case light.ColorModeColorTemp:
			v, err := item(values, "color_temp")
			if err != nil {
				return err
			}
			var k int64
			if l.ctKelvin {
				i, isInt := v.(int64)
				if !isInt {
					return pyval.TypeError("not an integer")
				}
				k = i
			} else {
				m, err := pyval.PyFloat(v)
				if _, isStr := v.(string); err != nil || isStr || v == nil {
					return pyval.TypeError("unsupported operand type(s) for /")
				}
				if m == 0 {
					return pyval.Errorf("ZeroDivisionError", "division by zero")
				}
				kk, _ := color.MiredToKelvin(m)
				k = int64(kk)
			}
			l.AttrColorTempKelvin = &k
		case light.ColorModeHS:
			c, err := colorValues(values, pyval.PyFloat, "h", "s")
			if err != nil {
				return err
			}
			l.AttrHSColor = pair2(c)
		case light.ColorModeRGB:
			c, err := colorValues(values, pyInt, "r", "g", "b")
			if err != nil {
				return err
			}
			l.AttrRGBColor = rgb3(c)
		case light.ColorModeRGBW:
			c, err := colorValues(values, pyInt, "r", "g", "b", "w")
			if err != nil {
				return err
			}
			l.AttrRGBWColor = rgb4(c)
		case light.ColorModeRGBWW:
			c, err := colorValues(values, pyInt, "r", "g", "b", "c", "w")
			if err != nil {
				return err
			}
			l.AttrRGBWWColor = rgb5(c)
		case light.ColorModeXY:
			c, err := colorValues(values, pyval.PyFloat, "x", "y")
			if err != nil {
				return err
			}
			l.AttrXYColor = pair2(c)
		case light.ColorModeWhite:
		default:
			return nil
		}
		l.AttrColorMode = new(mode)
		return nil
	}()
	if pe, ok := err.(*pyval.Error); ok && pe.Kind == "ZeroDivisionError" {
		return err
	}
	if err != nil {
		l.m.log.Warn(fmt.Sprintf("Invalid or incomplete color value '%s' received for entity %s", pyval.Str(values), l.EntityID()))
	}
	return nil
}

// stateReceived is _state_received.
//
// shortcut: an effect that is neither a string nor null is stored as its
// str(); HA stores the JSON value.
func (l *mqttLightJSON) stateReceived(msg receiveMessage) error {
	raw, isStr := msg.Payload.(string)
	if !isStr {
		raw = string(msg.Payload.([]byte))
	}
	j, err := pyval.FromJSON([]byte(raw))
	if err != nil {
		return pyval.Errorf("JSONDecodeError", "%s", err.Error())
	}
	values, ok := j.(*pyval.Dict)
	if !ok {
		return pyval.ValueError("Expected JSON to be parsed as a dict got <class '%s'>", pyval.TypeName(j))
	}
	state, err := item(values, "state")
	if err != nil {
		return err
	}
	switch state {
	case "ON":
		l.AttrIsOn = new(true)
	case "OFF":
		l.AttrIsOn = new(false)
	case nil:
		l.AttrIsOn = nil
	}
	if _, ok := values.GetStr("color_mode"); ok {
		if err := l.updateColor(values); err != nil {
			return err
		}
	}
	if light.BrightnessSupported(l.AttrSupportedColorModes) {
		if b, ok := values.GetStr("brightness"); ok {
			if err := l.brightnessReceived(b); err != nil {
				return err
			}
		}
	}
	if sf := l.Attr.SupportedFeatures; sf != nil && *sf != 0 {
		if e, ok := values.GetStr("effect"); ok {
			l.AttrEffect = restoredStr(e)
		}
	}
	return nil
}

// brightnessReceived is the brightness part of _state_received.
func (l *mqttLightJSON) brightnessReceived(b any) error {
	if !pyval.Truthy(b) {
		l.m.log.Debug("Ignoring zero brightness value for entity " + l.EntityID())
		return nil
	}
	var x float64
	switch v := b.(type) {
	case int64:
		x = float64(v)
	case float64:
		x = v
	case bool:
		x = 1
	default:
		x = math.NaN()
	}
	s := float64(getInt(l.conf, "brightness_scale", 255))
	r := color.ScaleToRangedValue([2]float64{1, s}, [2]float64{1, 255}, x)
	if math.IsInf(r, 0) {
		return pyval.Errorf("OverflowError", "cannot convert float infinity to integer")
	}
	if math.IsNaN(r) {
		l.m.log.Warn(fmt.Sprintf("Invalid brightness value '%s' received for entity %s", pyval.Str(b), l.EntityID()))
		return nil
	}
	l.AttrBrightness = new(int64(color.ValueToBrightness([2]float64{1, s}, x)))
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (l *mqttLightJSON) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	l.addSubscription(out, "state_topic", l.stateReceived, l.lightTrack)
	return out
}

// subscribed is the rest of _subscribe_topics.
func (l *mqttLightJSON) subscribed() {
	l.Mutate(func() {
		last := l.LastState()
		if !l.optimistic || last == nil {
			return
		}
		a := last.Attributes
		l.AttrIsOn = new(last.State == entity.StateOn)
		if v, ok := a.GetStr(light.AttrBrightness); ok {
			l.AttrBrightness = restoredInt(v)
		}
		if v, _ := a.GetStr(light.AttrColorMode); pyval.Truthy(v) {
			l.AttrColorMode = restoredStr(v)
		}
		if v, ok := a.GetStr(light.AttrColorTempKelvin); ok {
			l.AttrColorTempKelvin = restoredInt(v)
		}
		if v, ok := a.GetStr(light.AttrEffect); ok {
			l.AttrEffect = restoredStr(v)
		}
		if v, ok := a.GetStr(light.AttrHSColor); ok {
			l.AttrHSColor = restoredFloats2(v)
		}
		if v, ok := a.GetStr(light.AttrRGBColor); ok {
			l.AttrRGBColor = rgb3(restoredInts(v, 3))
		}
		if v, ok := a.GetStr(light.AttrRGBWColor); ok {
			l.AttrRGBWColor = rgb4(restoredInts(v, 4))
		}
		if v, ok := a.GetStr(light.AttrRGBWWColor); ok {
			l.AttrRGBWWColor = rgb5(restoredInts(v, 5))
		}
		if v, ok := a.GetStr(light.AttrXYColor); ok {
			l.AttrXYColor = restoredFloats2(v)
		}
	})
}

// flashAndTransition is _set_flash_and_transition.
func flashAndTransition(conf, msg, params *pyval.Dict) {
	if t, ok := params.GetStr(light.AttrTransition); ok {
		_ = msg.Set("transition", t)
	}
	switch fl, _ := params.GetStr(light.AttrFlash); fl {
	case light.FlashLong:
		_ = msg.Set("flash", must(conf.GetStr("flash_time_long")))
	case light.FlashShort:
		_ = msg.Set("flash", must(conf.GetStr("flash_time_short")))
	}
}

// publishJSON publishes json_dumps(msg).
func (l *mqttLightJSON) publishJSON(ctx context.Context, conf, msg *pyval.Dict) error {
	b, err := pyval.Orjson(msg)
	if err != nil {
		return err
	}
	return l.publishWithConfig(ctx, getStr(conf, "command_topic", ""), string(b))
}

// TurnOn is async_turn_on.
func (l *mqttLightJSON) TurnOn(ctx context.Context, params *pyval.Dict) error {
	var conf *pyval.Dict
	var optimistic, ctKelvin bool
	var modes []string
	l.Mutate(func() {
		conf, optimistic, ctKelvin, modes = l.conf, l.optimistic, l.ctKelvin, l.AttrSupportedColorModes
	})
	supports := func(m string) bool {
		return slices.Contains(modes, m)
	}
	msg := pyval.DictOf("state", "ON")
	var sets []func()
	bri, hasBri := paramInt(params, light.AttrBrightness)
	// scale is _scale_rgbxx, which pops the brightness.
	scale := func(c []int64) []int64 {
		b := int64(255)
		if !conf.BoolOr("brightness", false) && hasBri {
			b, hasBri = bri, false
		}
		out := make([]int64, len(c))
		for i, x := range c {
			out[i] = int64(math.RoundToEven(float64(x) / 255 * float64(b)))
		}
		return out
	}
	setColor := func(kv ...any) { _ = msg.Set("color", pyval.DictOf(kv...)) }

	if hs, ok := paramFloats(params, light.AttrHSColor); ok && supports(light.ColorModeHS) {
		setColor("h", hs[0], "s", hs[1])
		sets = append(sets, func() { l.AttrColorMode = new(light.ColorModeHS); l.AttrHSColor = pair2(hs) })
	}
	if c, ok := paramInts(params, light.AttrRGBColor); ok && supports(light.ColorModeRGB) {
		c = scale(c)
		setColor("r", c[0], "g", c[1], "b", c[2])
		sets = append(sets, func() { l.AttrColorMode = new(light.ColorModeRGB); l.AttrRGBColor = rgb3(c) })
	}
	if c, ok := paramInts(params, light.AttrRGBWColor); ok && supports(light.ColorModeRGBW) {
		c = scale(c)
		setColor("r", c[0], "g", c[1], "b", c[2], "w", c[3])
		sets = append(sets, func() { l.AttrColorMode = new(light.ColorModeRGBW); l.AttrRGBWColor = rgb4(c) })
	}
	if c, ok := paramInts(params, light.AttrRGBWWColor); ok && supports(light.ColorModeRGBWW) {
		c = scale(c)
		setColor("r", c[0], "g", c[1], "b", c[2], "c", c[3], "w", c[4])
		sets = append(sets, func() { l.AttrColorMode = new(light.ColorModeRGBWW); l.AttrRGBWWColor = rgb5(c) })
	}
	if xy, ok := paramFloats(params, light.AttrXYColor); ok && supports(light.ColorModeXY) {
		setColor("x", xy[0], "y", xy[1])
		sets = append(sets, func() { l.AttrColorMode = new(light.ColorModeXY); l.AttrXYColor = pair2(xy) })
	}
	flashAndTransition(conf, msg, params)
	if hasBri && light.BrightnessSupported(modes) {
		s := float64(getInt(conf, "brightness_scale", 255))
		dev := max(int64(math.RoundToEven(color.BrightnessToValue([2]float64{1, s}, float64(bri)))), 1)
		_ = msg.Set("brightness", dev)
		sets = append(sets, func() { l.AttrBrightness = &bri })
	}
	if k, ok := paramInt(params, light.AttrColorTempKelvin); ok {
		_ = msg.Set("color_temp", toDeviceTemp(k, ctKelvin))
		sets = append(sets, func() {
			l.AttrColorMode = new(light.ColorModeColorTemp)
			l.AttrColorTempKelvin = &k
			l.AttrHSColor = nil
		})
	}
	if e, ok := params.GetStr(light.AttrEffect); ok {
		_ = msg.Set("effect", e)
		sets = append(sets, func() { l.AttrEffect = restoredStr(e) })
	}
	if w, ok := paramInt(params, light.AttrWhite); ok && supports(light.ColorModeWhite) {
		s := int64(getInt(conf, "white_scale", 255))
		dev := max(min(int64(math.RoundToEven(float64(w)/255*float64(s))), s), 1)
		_ = msg.Set("white", dev)
		sets = append(sets, func() { l.AttrColorMode = new(light.ColorModeWhite); l.AttrBrightness = &w })
	}
	if err := l.publishJSON(ctx, conf, msg); err != nil {
		return err
	}
	l.writeIf(func() bool {
		if !optimistic {
			return false
		}
		for _, fn := range sets {
			fn()
		}
		l.AttrIsOn = new(true)
		return true
	})
	return nil
}

// TurnOff is async_turn_off.
func (l *mqttLightJSON) TurnOff(ctx context.Context, params *pyval.Dict) error {
	var conf *pyval.Dict
	l.Mutate(func() { conf = l.conf })
	msg := pyval.DictOf("state", "OFF")
	flashAndTransition(conf, msg, params)
	if err := l.publishJSON(ctx, conf, msg); err != nil {
		return err
	}
	l.writeIf(func() bool {
		if l.optimistic {
			l.AttrIsOn = new(false)
		}
		return l.optimistic
	})
	return nil
}
