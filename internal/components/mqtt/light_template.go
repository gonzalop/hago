package mqtt

// This file is HA's components/mqtt/light/schema_template.py.

import (
	"context"
	"fmt"
	"slices"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

var templateLightValueTemplates = []string{
	"blue_template", "brightness_template", "color_temp_template", "effect_template", "green_template",
	"red_template", "state_template",
}

// lightTemplateFields is PLATFORM_SCHEMA_MODERN_TEMPLATE without the
// common entity fields.
func (s *schemas) lightTemplateFields() []schema.Field {
	tpl := templateV(s.env)
	fields := append(rwFields(), lightCommonFields()...)
	for _, k := range templateLightValueTemplates {
		fields = append(fields, f(optional(k), tpl))
	}
	return append(fields,
		f(schema.Required("command_off_template"), tpl),
		f(schema.Required("command_on_template"), tpl),
	)
}

// mqttLightTemplate is MqttLightTemplate.
type mqttLightTemplate struct {
	lightBase

	optimistic    bool
	fixedMode     string
	cmdOn, cmdOff *commandTemplate
	tpl           map[string]*valueTemplate
}

// setupFromConfig is MqttLightTemplate._setup_from_config.
func (l *mqttLightTemplate) setupFromConfig(conf *pyval.Dict) {
	l.conf = conf
	l.setupCommon(conf)
	l.cmdOn = l.newCommandTemplate(conf, "command_on_template")
	l.cmdOff = l.newCommandTemplate(conf, "command_off_template")
	l.tpl = map[string]*valueTemplate{}
	for _, k := range templateLightValueTemplates {
		l.tpl[k] = l.newValueTemplate(conf, k, nil)
	}
	l.optimistic = conf.BoolOr("optimistic", false) || !hasKey(conf, "state_topic") || !hasKey(conf, "state_template")
	l.Attr.AssumedState = l.optimistic
	modes := []string{light.ColorModeOnOff}
	if hasKey(conf, "brightness_template") {
		modes = append(modes, light.ColorModeBrightness)
	}
	if hasKey(conf, "color_temp_template") {
		modes = append(modes, light.ColorModeColorTemp)
	}
	if l.hasRGB(conf) {
		modes = append(modes, light.ColorModeHS)
	}
	l.AttrSupportedColorModes, _ = light.FilterSupportedColorModes(modes)
	l.fixedMode = ""
	l.AttrColorMode = new(light.ColorModeUnknown)
	if len(l.AttrSupportedColorModes) == 1 {
		l.fixedMode = l.AttrSupportedColorModes[0]
		l.AttrColorMode = new(l.fixedMode)
	}
	sf := int64(light.FeatureFlash | light.FeatureTransition)
	if hasKey(conf, "effect_list") {
		sf |= light.FeatureEffect
	}
	l.Attr.SupportedFeatures = &sf
}

func (l *mqttLightTemplate) hasRGB(conf *pyval.Dict) bool {
	return hasKey(conf, "red_template") && hasKey(conf, "green_template") && hasKey(conf, "blue_template")
}

// updateColorMode is _update_color_mode.
func (l *mqttLightTemplate) updateColorMode() {
	if l.fixedMode != "" {
		return
	}
	mode := light.ColorModeColorTemp
	if l.AttrHSColor != nil {
		mode = light.ColorModeHS
	}
	l.AttrColorMode = &mode
}

// render renders a value template against the payload; ok is false
// (with the debug message logged) for an empty value.
func (l *mqttLightTemplate) render(msg receiveMessage, key, what string) (any, bool, error) {
	v, err := l.tpl[key].render(msg.Payload, sentinelNone)
	if err != nil {
		return nil, false, err
	}
	v = pyPayload(v)
	if !pyval.Truthy(v) {
		if what != "" {
			l.m.log.Debug(fmt.Sprintf("Ignoring message from '%s' with empty %s value", msg.Topic, what))
		}
		return v, false, nil
	}
	return v, true, nil
}

// stateReceived is _state_received.
func (l *mqttLightTemplate) stateReceived(msg receiveMessage) error {
	conf := l.conf
	if v, ok, err := l.render(msg, "state_template", "state"); err != nil {
		return err
	} else if ok {
		switch v {
		case entity.StateOn:
			l.AttrIsOn = new(true)
		case entity.StateOff:
			l.AttrIsOn = new(false)
		case payloadNone:
			l.AttrIsOn = nil
		default:
			l.m.log.Warn(fmt.Sprintf("Invalid state value '%s' received from %s", pyval.Str(v), msg.Topic))
		}
	}
	if hasKey(conf, "brightness_template") {
		if v, ok, err := l.render(msg, "brightness_template", "brightness"); err != nil {
			return err
		} else if ok {
			switch b, err := pyInt(v); {
			case err != nil:
				l.m.log.Warn(fmt.Sprintf("Invalid brightness value '%s' received from %s", pyval.Str(v), msg.Topic))
			case b == 0:
				l.m.log.Debug("Ignoring zero brightness value for entity " + l.EntityID())
			default:
				l.AttrBrightness = &b
			}
		}
	}
	if hasKey(conf, "color_temp_template") {
		if v, ok, err := l.render(msg, "color_temp_template", "color temperature"); err != nil {
			return err
		} else if ok {
			if err := l.colorTempReceived(v); err != nil {
				if pe, isPy := err.(*pyval.Error); !isPy || pe.Kind != "ValueError" {
					return err
				}
				l.m.log.Warn(fmt.Sprintf("Invalid color temperature value '%s' received from %s", pyval.Str(v), msg.Topic))
			}
		}
	}
	if l.hasRGB(conf) {
		r, okR, err := l.render(msg, "red_template", "")
		if err != nil {
			return err
		}
		g, okG, err := l.render(msg, "green_template", "")
		if err != nil {
			return err
		}
		b, okB, err := l.render(msg, "blue_template", "")
		if err != nil {
			return err
		}
		switch {
		case !okR || !okG || !okB:
			l.m.log.Debug(fmt.Sprintf("Ignoring message from '%s' with empty color value", msg.Topic))
		case r == payloadNone && g == payloadNone && b == payloadNone:
			l.AttrHSColor = nil
			l.updateColorMode()
		default:
			c := make([]int64, 3)
			for i, v := range []any{r, g, b} {
				if c[i], err = pyInt(v); err != nil {
					break
				}
			}
			if err != nil {
				l.m.log.Warn("Invalid color value received from " + msg.Topic)
				break
			}
			hs := color.RGBToHS(float64(c[0]), float64(c[1]), float64(c[2]))
			l.AttrHSColor = &hs
			l.updateColorMode()
		}
	}
	if hasKey(conf, "effect_template") {
		if v, ok, err := l.render(msg, "effect_template", "effect"); err != nil {
			return err
		} else if ok {
			list, has := conf.GetStr("effect_list")
			if !has {
				return pyval.Errorf("KeyError", "'effect_list'")
			}
			s := pyval.Str(v)
			if items := list.(*pyval.List).Items; len(items) > 0 && slices.ContainsFunc(items, func(it any) bool { return pyval.Equal(it, s) }) {
				l.AttrEffect = &s
			} else {
				l.m.log.Warn(fmt.Sprintf("Unsupported effect value '%s' received from %s", s, msg.Topic))
			}
		}
	}
	return nil
}

// colorTempReceived is the color temperature part of _state_received.
func (l *mqttLightTemplate) colorTempReceived(v any) error {
	if !l.ctKelvin && v == payloadNone {
		l.AttrColorTempKelvin = nil
		l.updateColorMode()
		return nil
	}
	i, err := pyInt(v)
	if err != nil {
		return err
	}
	k, err := l.fromDeviceTemp(i)
	if err != nil {
		return err
	}
	l.AttrColorTempKelvin = &k
	l.updateColorMode()
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (l *mqttLightTemplate) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	l.addSubscription(out, "state_topic", l.stateReceived, l.lightTrack)
	return out
}

// subscribed is the rest of _subscribe_topics.
func (l *mqttLightTemplate) subscribed() {
	l.Mutate(func() {
		last := l.LastState()
		if !l.optimistic || last == nil {
			return
		}
		a := last.Attributes
		l.AttrIsOn = new(last.State == entity.StateOn)
		if v, _ := a.GetStr(light.AttrBrightness); pyval.Truthy(v) {
			l.AttrBrightness = restoredInt(v)
		}
		if v, _ := a.GetStr(light.AttrHSColor); pyval.Truthy(v) {
			l.AttrHSColor = restoredFloats2(v)
			l.updateColorMode()
		}
		if v, _ := a.GetStr(light.AttrColorTempKelvin); pyval.Truthy(v) {
			l.AttrColorTempKelvin = restoredInt(v)
		}
		if v, _ := a.GetStr(light.AttrEffect); pyval.Truthy(v) {
			l.AttrEffect = restoredStr(v)
		}
	})
}

// TurnOn is async_turn_on.
func (l *mqttLightTemplate) TurnOn(ctx context.Context, params *pyval.Dict) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	var optimistic, ctKelvin bool
	var bri *int64
	l.Mutate(func() {
		conf, cmd, optimistic, ctKelvin, bri = l.conf, l.cmdOn, l.optimistic, l.ctKelvin, l.AttrBrightness
	})
	values := map[string]any{"state": true}
	var sets []func()
	b, hasBri := paramInt(params, light.AttrBrightness)
	if hasBri {
		values["brightness"] = b
		sets = append(sets, func() { l.AttrBrightness = &b })
	}
	if k, ok := paramInt(params, light.AttrColorTempKelvin); ok {
		values["color_temp"] = toDeviceTemp(k, ctKelvin)
		sets = append(sets, func() {
			l.AttrColorTempKelvin = &k
			l.AttrHSColor = nil
			l.updateColorMode()
		})
	}
	if hs, ok := paramFloats(params, light.AttrHSColor); ok {
		v := int64(255)
		switch {
		case hasKey(conf, "brightness_template"):
		case hasBri:
			v = b
		case bri != nil:
			v = *bri
		}
		rgb := color.HSVToRGB(hs[0], hs[1], float64(v)/255*100)
		values["red"], values["green"], values["blue"] = int64(rgb[0]), int64(rgb[1]), int64(rgb[2])
		values["hue"], values["sat"] = hs[0], hs[1]
		sets = append(sets, func() {
			l.AttrColorTempKelvin = nil
			l.AttrHSColor = pair2(hs)
			l.updateColorMode()
		})
	}
	if e, ok := params.GetStr(light.AttrEffect); ok {
		values["effect"] = e
		sets = append(sets, func() { l.AttrEffect = restoredStr(e) })
	}
	if fl, ok := params.GetStr(light.AttrFlash); ok {
		values["flash"] = fl
	}
	if t, ok := params.GetStr(light.AttrTransition); ok {
		values["transition"] = t
	}
	payload, err := cmd.renderVars(nil, values)
	if err != nil {
		return err
	}
	if err := l.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload); err != nil {
		return err
	}
	l.writeIf(func() bool {
		if !optimistic {
			return false
		}
		l.AttrIsOn = new(true)
		for _, fn := range sets {
			fn()
		}
		return true
	})
	return nil
}

// TurnOff is async_turn_off.
func (l *mqttLightTemplate) TurnOff(ctx context.Context, params *pyval.Dict) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	l.Mutate(func() { conf, cmd = l.conf, l.cmdOff })
	values := map[string]any{"state": false}
	if t, ok := params.GetStr(light.AttrTransition); ok {
		values["transition"] = t
	}
	payload, err := cmd.renderVars(nil, values)
	if err != nil {
		return err
	}
	if err := l.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload); err != nil {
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
