package mqtt

// This file is HA's components/mqtt/light/schema_basic.py.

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

var basicCommandTemplates = []string{
	"brightness_command_template", "color_temp_command_template", "effect_command_template", "hs_command_template",
	"rgb_command_template", "rgbw_command_template", "rgbww_command_template", "xy_command_template",
}

var basicValueTemplates = []string{
	"brightness_value_template", "color_mode_value_template", "color_temp_value_template", "effect_value_template",
	"hs_value_template", "rgb_value_template", "rgbw_value_template", "rgbww_value_template",
	"state_value_template", "xy_value_template",
}

// lightBasicFields is PLATFORM_SCHEMA_MODERN_BASIC without the common
// entity fields.
func (s *schemas) lightBasicFields() []schema.Field {
	tpl := templateV(s.env)
	fields := append(rwFields(), lightCommonFields()...)
	for _, k := range basicCommandTemplates {
		fields = append(fields, f(optional(k), tpl))
	}
	for _, k := range basicValueTemplates {
		fields = append(fields, f(optional(k), tpl))
	}
	for _, k := range []string{"brightness", "color_temp", "effect", "hs", "rgb", "rgbw", "rgbww", "xy"} {
		fields = append(fields,
			f(optional(k+"_command_topic"), validPublishTopic),
			f(optional(k+"_state_topic"), validSubscribeTopic))
	}
	return append(fields,
		scaleField("brightness_scale"),
		f(optional("color_mode_state_topic"), validSubscribeTopic),
		f(def("on_command_type", "last"), schema.In("first", "last", "brightness")),
		f(def("payload_off", "OFF"), str),
		f(def("payload_on", "ON"), str),
		f(optional("white_command_topic"), validPublishTopic),
		scaleField("white_scale"),
	)
}

// mqttLight is MqttLight.
type mqttLight struct {
	lightBase

	cmd        map[string]*commandTemplate
	tpl        map[string]*valueTemplate
	optimistic bool
	// opt are the _optimistic_<attribute> flags.
	opt map[string]bool
}

func (l *mqttLight) topic(key string) (string, bool) {
	v, ok := l.conf.GetStr(key)
	if !ok || v == nil {
		return "", false
	}
	return pyval.Str(v), true
}

func (l *mqttLight) has(key string) bool {
	_, ok := l.topic(key)
	return ok
}

// setupFromConfig is MqttLight._setup_from_config.
//
// shortcut: invalid supported colour modes (only white_command_topic)
// are kept and logged when the state is written; HA fails to set the
// entity up.
func (l *mqttLight) setupFromConfig(conf *pyval.Dict) {
	l.conf = conf
	l.setupCommon(conf)
	l.tpl = map[string]*valueTemplate{}
	for _, k := range basicValueTemplates {
		l.tpl[k] = l.newValueTemplate(conf, k, nil)
	}
	l.cmd = map[string]*commandTemplate{}
	for _, k := range basicCommandTemplates {
		l.cmd[k] = l.newCommandTemplate(conf, k)
	}
	optimistic := conf.BoolOr("optimistic", false)
	noState := func(k string) bool { return optimistic || !l.has(k) }
	l.optimistic = noState("state_topic")
	l.Attr.AssumedState = l.optimistic
	l.opt = map[string]bool{
		"color_mode":        noState("color_mode_state_topic"),
		"rgb_color":         noState("rgb_state_topic"),
		"rgbw_color":        noState("rgbw_state_topic"),
		"rgbww_color":       noState("rgbww_state_topic"),
		"color_temp_kelvin": noState("color_temp_state_topic"),
		"effect":            noState("effect_state_topic"),
		"hs_color":          noState("hs_state_topic"),
		"xy_color":          noState("xy_state_topic"),
		"brightness": optimistic ||
			(l.has("brightness_command_topic") && !l.has("brightness_state_topic")) ||
			(!l.has("brightness_command_topic") && !l.has("rgb_state_topic")),
	}
	var modes []string
	for _, m := range []struct{ topic, mode string }{
		{"color_temp_command_topic", light.ColorModeColorTemp},
		{"hs_command_topic", light.ColorModeHS},
		{"rgb_command_topic", light.ColorModeRGB},
		{"rgbw_command_topic", light.ColorModeRGBW},
		{"rgbww_command_topic", light.ColorModeRGBWW},
		{"white_command_topic", light.ColorModeWhite},
		{"xy_command_topic", light.ColorModeXY},
	} {
		if l.has(m.topic) {
			modes = append(modes, m.mode)
			if m.mode != light.ColorModeWhite {
				l.AttrColorMode = new(m.mode)
			}
		}
	}
	if len(modes) > 1 {
		l.AttrColorMode = new(light.ColorModeUnknown)
	}
	if len(modes) == 0 {
		mode := light.ColorModeOnOff
		if l.has("brightness_command_topic") {
			mode = light.ColorModeBrightness
		}
		l.AttrColorMode = new(mode)
		modes = []string{mode}
	}
	l.AttrSupportedColorModes = modes
	var sf int64
	if l.has("effect_command_topic") {
		sf = light.FeatureEffect
	}
	l.Attr.SupportedFeatures = &sf
}

// empty reports a rendered payload HA ignores (PayloadSentinel.DEFAULT or
// falsy).
func empty(p any) bool { return p == sentinelDefault || !pyval.Truthy(pyPayload(p)) }

// stateReceived is _state_received.
func (l *mqttLight) stateReceived(msg receiveMessage) error {
	p, err := l.tpl["state_value_template"].render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(pyPayload(p)) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty state message from '%s'", msg.Topic))
		return nil
	}
	switch p {
	case getStr(l.conf, "payload_on", ""):
		l.AttrIsOn = new(true)
	case getStr(l.conf, "payload_off", ""):
		l.AttrIsOn = new(false)
	case payloadNone:
		l.AttrIsOn = nil
	}
	return nil
}

// brightnessReceived is _brightness_received.
func (l *mqttLight) brightnessReceived(msg receiveMessage) error {
	p, err := l.tpl["brightness_value_template"].render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	if empty(p) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty brightness message from '%s'", msg.Topic))
		return nil
	}
	v, err := pyval.PyFloat(pyPayload(p))
	if err != nil {
		return err
	}
	if v == 0 {
		l.m.log.Debug(fmt.Sprintf("Ignoring zero brightness from '%s'", msg.Topic))
		return nil
	}
	b, err := pyRound(v / float64(getInt(l.conf, "brightness_scale", 255)) * 255)
	if err != nil {
		return err
	}
	l.AttrBrightness = new(min(b, 255))
	return nil
}

// pyRound is round(x) of a float.
func pyRound(x float64) (int64, error) {
	if math.IsNaN(x) {
		return 0, pyval.ValueError("cannot convert float NaN to integer")
	}
	if math.IsInf(x, 0) {
		return 0, pyval.Errorf("OverflowError", "cannot convert float infinity to integer")
	}
	return int64(math.RoundToEven(x)), nil
}

// rgbxReceived is _rgbx_received; n is the colour's length.
//
// shortcut: a colour with the wrong number of components is returned as
// a TypeError; HA stores an RGB colour of any length.
func (l *mqttLight) rgbxReceived(msg receiveMessage, tpl, mode string, n int) ([]int64, error) {
	p, err := l.tpl[tpl].render(msg.Payload, sentinelDefault)
	if err != nil {
		return nil, err
	}
	if empty(p) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty %s message from '%s'", mode, msg.Topic))
		return nil, nil
	}
	c, err := splitInts(pyPayload(p))
	if err != nil {
		return nil, err
	}
	if len(c) != n {
		return nil, pyval.TypeError("expected %d color components, got %d", n, len(c))
	}
	if l.opt["color_mode"] {
		l.AttrColorMode = new(mode)
	}
	if l.has("brightness_state_topic") {
		return c, nil
	}
	f := make([]float64, n)
	for i, x := range c {
		f[i] = float64(x)
	}
	var rgb [3]int
	switch n {
	case 3:
		rgb = [3]int{int(c[0]), int(c[1]), int(c[2])}
	case 4:
		rgb = color.RGBWToRGB(f[0], f[1], f[2], f[3])
	default:
		if rgb, err = color.RGBWWToRGB(f[0], f[1], f[2], f[3], f[4],
			float64(l.MinColorTempKelvin()), float64(l.MaxColorTempKelvin())); err != nil {
			return nil, err
		}
	}
	bri := int64(slices.Max(rgb[:]))
	if bri == 0 {
		l.m.log.Debug(fmt.Sprintf("Ignoring %s message with zero rgb brightness from '%s'", mode, msg.Topic))
		return nil, nil
	}
	l.AttrBrightness = &bri
	for i, x := range c {
		c[i] = min(int64(math.RoundToEven(float64(x)/float64(bri)*255)), 255)
	}
	return c, nil
}

func (l *mqttLight) rgbReceived(msg receiveMessage) error {
	c, err := l.rgbxReceived(msg, "rgb_value_template", light.ColorModeRGB, 3)
	if c != nil {
		l.AttrRGBColor = rgb3(c)
	}
	return err
}

func (l *mqttLight) rgbwReceived(msg receiveMessage) error {
	c, err := l.rgbxReceived(msg, "rgbw_value_template", light.ColorModeRGBW, 4)
	if c != nil {
		l.AttrRGBWColor = rgb4(c)
	}
	return err
}

func (l *mqttLight) rgbwwReceived(msg receiveMessage) error {
	c, err := l.rgbxReceived(msg, "rgbww_value_template", light.ColorModeRGBWW, 5)
	if c != nil {
		l.AttrRGBWWColor = rgb5(c)
	}
	return err
}

// colorModeReceived is _color_mode_received.
func (l *mqttLight) colorModeReceived(msg receiveMessage) error {
	p, err := l.tpl["color_mode_value_template"].render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	if empty(p) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty color mode message from '%s'", msg.Topic))
		return nil
	}
	mode := pyval.Str(pyPayload(p))
	if mode != light.ColorModeUnknown && !slices.Contains(light.ValidColorModes, mode) {
		return pyval.ValueError("%s is not a valid ColorMode", pyval.Repr(mode))
	}
	l.AttrColorMode = &mode
	return nil
}

// colorTempReceived is _color_temp_received.
func (l *mqttLight) colorTempReceived(msg receiveMessage) error {
	p, err := l.tpl["color_temp_value_template"].render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	if empty(p) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty color temp message from '%s'", msg.Topic))
		return nil
	}
	if l.opt["color_mode"] {
		l.AttrColorMode = new(light.ColorModeColorTemp)
	}
	v, err := pyInt(pyPayload(p))
	if err != nil {
		return err
	}
	k, err := l.fromDeviceTemp(v)
	if err != nil {
		return err
	}
	l.AttrColorTempKelvin = &k
	return nil
}

// effectReceived is _effect_received.
func (l *mqttLight) effectReceived(msg receiveMessage) error {
	p, err := l.tpl["effect_value_template"].render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	if empty(p) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty effect message from '%s'", msg.Topic))
		return nil
	}
	l.AttrEffect = new(pyval.Str(pyPayload(p)))
	return nil
}

// hsReceived is _hs_received.
//
// shortcut: a colour with the wrong number of components is logged as a
// parse failure; HA stores it.
func (l *mqttLight) hsReceived(msg receiveMessage) error {
	p, err := l.tpl["hs_value_template"].render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	if empty(p) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty hs message from '%s'", msg.Topic))
		return nil
	}
	hs, err := splitFloats(pyPayload(p))
	if err != nil || len(hs) != 2 {
		l.m.log.Warn(fmt.Sprintf("Failed to parse hs state update: '%s'", pyval.Str(pyPayload(p))))
		return nil
	}
	if l.opt["color_mode"] {
		l.AttrColorMode = new(light.ColorModeHS)
	}
	l.AttrHSColor = pair2(hs)
	return nil
}

// xyReceived is _xy_received.
func (l *mqttLight) xyReceived(msg receiveMessage) error {
	p, err := l.tpl["xy_value_template"].render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	if empty(p) {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty xy-color message from '%s'", msg.Topic))
		return nil
	}
	xy, err := splitFloats(pyPayload(p))
	if err != nil {
		return err
	}
	if len(xy) != 2 {
		return pyval.TypeError("expected 2 color components, got %d", len(xy))
	}
	if l.opt["color_mode"] {
		l.AttrColorMode = new(light.ColorModeXY)
	}
	l.AttrXYColor = pair2(xy)
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (l *mqttLight) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	for _, s := range []struct {
		key string
		cb  func(receiveMessage) error
	}{
		{"state_topic", l.stateReceived},
		{"brightness_state_topic", l.brightnessReceived},
		{"rgb_state_topic", l.rgbReceived},
		{"rgbw_state_topic", l.rgbwReceived},
		{"rgbww_state_topic", l.rgbwwReceived},
		{"color_mode_state_topic", l.colorModeReceived},
		{"color_temp_state_topic", l.colorTempReceived},
		{"effect_state_topic", l.effectReceived},
		{"hs_state_topic", l.hsReceived},
		{"xy_state_topic", l.xyReceived},
	} {
		l.addSubscription(out, s.key, s.cb, l.lightTrack)
	}
	return out
}

// subscribed is the rest of _subscribe_topics: the optimistic attributes
// are restored.
func (l *mqttLight) subscribed() {
	l.Mutate(func() {
		last := l.LastState()
		if last == nil {
			return
		}
		if !l.has("state_topic") && l.optimistic {
			l.AttrIsOn = new(last.State == entity.StateOn)
		}
		restore := func(attr, cond string) {
			v, _ := last.Attributes.GetStr(attr)
			if !l.opt[cond] || !pyval.Truthy(v) {
				return
			}
			switch attr {
			case light.AttrBrightness:
				l.AttrBrightness = restoredInt(v)
			case light.AttrRGBColor:
				l.AttrRGBColor = rgb3(restoredInts(v, 3))
			case light.AttrRGBWColor:
				l.AttrRGBWColor = rgb4(restoredInts(v, 4))
			case light.AttrRGBWWColor:
				l.AttrRGBWWColor = rgb5(restoredInts(v, 5))
			case light.AttrHSColor:
				l.AttrHSColor = restoredFloats2(v)
			case light.AttrXYColor:
				l.AttrXYColor = restoredFloats2(v)
			case light.AttrColorMode:
				l.AttrColorMode = restoredStr(v)
			case light.AttrColorTempKelvin:
				l.AttrColorTempKelvin = restoredInt(v)
			case light.AttrEffect:
				l.AttrEffect = restoredStr(v)
			}
		}
		restore(light.AttrBrightness, "brightness")
		restore(light.AttrRGBColor, "rgb_color")
		restore(light.AttrHSColor, "rgb_color")
		restore(light.AttrRGBWColor, "rgbw_color")
		restore(light.AttrRGBWWColor, "rgbww_color")
		restore(light.AttrColorMode, "color_mode")
		restore(light.AttrColorTempKelvin, "color_temp_kelvin")
		restore(light.AttrEffect, "effect")
		restore(light.AttrHSColor, "hs_color")
		restore(light.AttrXYColor, "xy_color")
		restore(light.AttrHSColor, "xy_color")
	})
}

// TurnOn is async_turn_on.
//
// shortcut: the optimistic attributes are set once every payload is
// published; HA sets each after its publish, so a failing publish keeps
// the earlier ones (unwritten).
func (l *mqttLight) TurnOn(ctx context.Context, params *pyval.Dict) error {
	var (
		conf       *pyval.Dict
		cmd        map[string]*commandTemplate
		opt        map[string]bool
		optimistic bool
		ctKelvin   bool
		bri        *int64
		cur        [3][]int64 // rgb, rgbw, rgbww
	)
	l.Mutate(func() {
		conf, cmd, opt, optimistic, ctKelvin, bri = l.conf, l.cmd, l.opt, l.optimistic, l.ctKelvin, l.AttrBrightness
		if c := l.AttrRGBColor; c != nil {
			cur[0] = c[:]
		}
		if c := l.AttrRGBWColor; c != nil {
			cur[1] = c[:]
		}
		if c := l.AttrRGBWWColor; c != nil {
			cur[2] = c[:]
		}
	})
	has := func(k string) bool { return hasKey(conf, k) }
	publish := func(key string, payload any) error {
		return l.publishWithConfig(ctx, getStr(conf, key, "None"), payload)
	}
	var sets []func()
	shouldUpdate := false
	setOptimistic := func(cond, mode string, fn func()) {
		if !opt[cond] {
			return
		}
		shouldUpdate = true
		sets = append(sets, func() {
			if mode != "" && opt["color_mode"] {
				l.AttrColorMode = new(mode)
			}
			fn()
		})
	}
	briParam, hasBri := paramInt(params, light.AttrBrightness)
	_, hasWhite := params.GetStr(light.AttrWhite)
	curBri := int64(255)
	if bri != nil && *bri != 0 {
		curBri = *bri
	}

	onType := getStr(conf, "on_command_type", "last")
	if onType == "first" {
		if err := publish("command_topic", must(conf.GetStr("payload_on"))); err != nil {
			return err
		}
		shouldUpdate = true
	} else if onType == "brightness" && !hasBri && !hasWhite {
		briParam, hasBri = curBri, true
	}

	scale := func(c []int64, b int64) []int64 {
		if b < 0 {
			b = 255
			if !has("brightness_command_topic") && hasBri && briParam != 0 {
				b = briParam
			} else if !has("brightness_command_topic") {
				b = curBri
			}
		}
		out := make([]int64, len(c))
		for i, x := range c {
			out[i] = int64(float64(x*b) / 255)
		}
		return out
	}
	render := func(c []int64, key, mode string) (any, error) {
		keys := []string{"red", "green", "blue"}
		switch mode {
		case light.ColorModeRGBW:
			keys = append(keys, "white")
		case light.ColorModeRGBWW:
			keys = append(keys, "cold_white", "warm_white")
		}
		vars := map[string]any{}
		for i := range min(len(keys), len(c)) {
			vars[keys[i]] = c[i]
		}
		return cmd[key].renderVars(joinInts(c), vars)
	}

	if hs, ok := paramFloats(params, light.AttrHSColor); ok && has("hs_command_topic") {
		p, err := cmd["hs_command_template"].renderVars(pyval.Str(hs[0])+","+pyval.Str(hs[1]),
			map[string]any{"hue": hs[0], "sat": hs[1]})
		if err != nil {
			return err
		}
		if err := publish("hs_command_topic", p); err != nil {
			return err
		}
		setOptimistic("hs_color", light.ColorModeHS, func() { l.AttrHSColor = pair2(hs) })
	}
	type rgbx struct {
		attr, prefix, mode string
		set                func([]int64)
	}
	colors := []rgbx{
		{light.AttrRGBColor, "rgb", light.ColorModeRGB, func(c []int64) { l.AttrRGBColor = rgb3(c) }},
		{light.AttrRGBWColor, "rgbw", light.ColorModeRGBW, func(c []int64) { l.AttrRGBWColor = rgb4(c) }},
		{light.AttrRGBWWColor, "rgbww", light.ColorModeRGBWW, func(c []int64) { l.AttrRGBWWColor = rgb5(c) }},
	}
	for _, x := range colors {
		c, ok := paramInts(params, x.attr)
		if !ok || !has(x.prefix+"_command_topic") {
			continue
		}
		p, err := render(scale(c, -1), x.prefix+"_command_template", x.mode)
		if err != nil {
			return err
		}
		if err := publish(x.prefix+"_command_topic", p); err != nil {
			return err
		}
		setOptimistic(x.attr, x.mode, func() { x.set(c) })
	}
	if xy, ok := paramFloats(params, light.AttrXYColor); ok && has("xy_command_topic") {
		p, err := cmd["xy_command_template"].renderVars(pyval.Str(xy[0])+","+pyval.Str(xy[1]),
			map[string]any{"x": xy[0], "y": xy[1]})
		if err != nil {
			return err
		}
		if err := publish("xy_command_topic", p); err != nil {
			return err
		}
		setOptimistic("xy_color", light.ColorModeXY, func() { l.AttrXYColor = pair2(xy) })
	}

	setBri := func() { b := briParam; l.AttrBrightness = &b }
	if hasBri && has("brightness_command_topic") {
		s := int64(getInt(conf, "brightness_scale", 255))
		dev := max(min(int64(math.RoundToEven(float64(briParam)/255*float64(s))), s), 1)
		p, err := cmd["brightness_command_template"].render(dev)
		if err != nil {
			return err
		}
		if err := publish("brightness_command_topic", p); err != nil {
			return err
		}
		setOptimistic("brightness", "", setBri)
	} else if hasBri {
		for i, x := range colors {
			if _, ok := params.GetStr(x.attr); ok || !has(x.prefix+"_command_topic") {
				continue
			}
			c := cur[i]
			if c == nil {
				c = slices.Repeat([]int64{255}, 3+i)
			}
			p, err := render(scale(c, briParam), x.prefix+"_command_template", x.mode)
			if err != nil {
				return err
			}
			if err := publish(x.prefix+"_command_topic", p); err != nil {
				return err
			}
			setOptimistic("brightness", "", setBri)
			break
		}
	}
	if k, ok := paramInt(params, light.AttrColorTempKelvin); ok && has("color_temp_command_topic") {
		p, err := cmd["color_temp_command_template"].render(toDeviceTemp(k, ctKelvin))
		if err != nil {
			return err
		}
		if err := publish("color_temp_command_topic", p); err != nil {
			return err
		}
		setOptimistic("color_temp_kelvin", light.ColorModeColorTemp, func() { l.AttrColorTempKelvin = &k })
	}
	if e, ok := params.GetStr(light.AttrEffect); ok && has("effect_command_topic") && has("effect_list") {
		effect := pyval.Str(e)
		list, _ := conf.GetStr("effect_list")
		if slices.ContainsFunc(list.(*pyval.List).Items, func(it any) bool { return pyval.Equal(it, e) }) {
			p, err := cmd["effect_command_template"].render(e)
			if err != nil {
				return err
			}
			if err := publish("effect_command_topic", p); err != nil {
				return err
			}
			setOptimistic("effect", "", func() { l.AttrEffect = &effect })
		}
	}
	if w, ok := params.GetStr(light.AttrWhite); ok && has("white_command_topic") {
		wf, err := pyval.PyFloat(w)
		if err != nil {
			return err
		}
		s := int64(getInt(conf, "white_scale", 255))
		if err := publish("white_command_topic", min(int64(math.RoundToEven(wf/255*float64(s))), s)); err != nil {
			return err
		}
		wi, _ := pyInt(w)
		setOptimistic("brightness", light.ColorModeWhite, func() { l.AttrBrightness = &wi })
	}
	if onType == "last" {
		if err := publish("command_topic", must(conf.GetStr("payload_on"))); err != nil {
			return err
		}
		shouldUpdate = true
	}
	if optimistic {
		shouldUpdate = true
	}
	l.writeIf(func() bool {
		for _, fn := range sets {
			fn()
		}
		if optimistic {
			l.AttrIsOn = new(true)
		}
		return shouldUpdate
	})
	return nil
}

// TurnOff is async_turn_off.
func (l *mqttLight) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	var conf *pyval.Dict
	l.Mutate(func() { conf = l.conf })
	if err := l.publishWithConfig(ctx, getStr(conf, "command_topic", ""), must(conf.GetStr("payload_off"))); err != nil {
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
